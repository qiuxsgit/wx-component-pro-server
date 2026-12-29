package mpdev

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type ComponentDomainChange struct {
	Action           string                  `json:"action"`
	Domains          []string                `json:"domains"`
	IncludePublished *bool                   `json:"include_published"`
	Expected         wxopen.ComponentDomains `json:"expected"`
}

type PublishInput struct {
	Server   wxopen.ComponentDomains `json:"server"`
	Business wxopen.ComponentDomains `json:"business"`
}

type DomainPublishResult struct {
	Status   string                   `json:"status"`
	Snapshot *wxopen.ComponentDomains `json:"snapshot"`
	Message  string                   `json:"message"`
}

type PublishResult struct {
	Server   DomainPublishResult `json:"server"`
	Business DomainPublishResult `json:"business"`
}

var (
	ErrDomainBusy     = errors.New("服务商域名操作中，请稍后刷新")
	ErrDomainInvalid  = errors.New("服务商域名参数有误")
	ErrDomainConflict = errors.New("微信域名版本缺失或列表已变化，请刷新核对")
	ErrDomainUnknown  = errors.New("域名修改结果待核实，请先刷新核对")
)

func (s *Service) DomainConfirmFile(ctx context.Context) (*wxopen.DomainFile, error) {
	token, err := s.d.ComponentToken.Token(ctx)
	if err != nil {
		return nil, err
	}
	file, err := s.d.Wx.DomainConfirmFile(ctx, token)
	if err != nil {
		return nil, domainAPIError(err, token, nil)
	}
	if file.FileContent == "" || file.FileName == "" {
		return nil, errors.New("微信未返回完整校验文件")
	}
	return file, nil
}

// 服务商的两类 modify 接口共用同一把锁，查询和写后回读也在锁内。
func (s *Service) withDomainLock(ctx context.Context, run func(context.Context, string) error) error {
	const key = "wxcp:mp:component-domains"
	owner := rand.Text()
	ok, err := s.d.Cache.SetNX(ctx, key, owner, time.Minute)
	if err != nil {
		return err
	}
	if !ok {
		return ErrDomainBusy
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := s.d.Cache.ReleaseLock(cleanup, key, owner); err != nil {
			s.d.Logger.Error("释放服务商域名锁失败", "err", err)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, 50*time.Second)
	defer cancel()
	token, err := s.d.ComponentToken.Token(ctx)
	if err != nil {
		return err
	}
	return run(ctx, token)
}

var domainLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func validComponentDomain(kind, d string) bool {
	host, port, hasPort := strings.Cut(d, ":")
	if hasPort {
		n, err := strconv.ParseUint(port, 10, 16)
		if kind != "server" || err != nil || n == 0 {
			return false
		}
	}
	labels := strings.Split(host, ".")
	if len(host) > 253 || len(labels) < 2 || strings.Trim(labels[len(labels)-1], "0123456789") == "" {
		return false
	}
	for _, label := range labels {
		if !domainLabel.MatchString(label) {
			return false
		}
	}
	return true
}

func domainSet(list []string) []string {
	normalized := slices.Clone(list)
	for i, d := range normalized {
		normalized[i] = strings.ToLower(d)
	}
	slices.Sort(normalized)
	return slices.Compact(normalized)
}

func matchesDomains(current, expected wxopen.ComponentDomains, both bool) bool {
	same := func(a, b []string) bool { return a != nil && b != nil && slices.Equal(domainSet(a), domainSet(b)) }
	return same(current.Testing, expected.Testing) && (!both || same(current.Published, expected.Published))
}

// 微信开放平台已有记录可能包含协议和根路径，服务商接口只提交主机和显式端口。
func componentHosts(kind string, list []string) []string {
	if list == nil {
		return nil
	}
	hosts := make([]string, 0, len(list))
	seen := make(map[string]bool, len(list))
	for _, value := range list {
		host := strings.ToLower(strings.TrimSpace(value))
		if strings.HasPrefix(host, "https://") {
			host = strings.TrimPrefix(host, "https://")
		} else if kind == "server" {
			host = strings.TrimPrefix(host, "wss://")
		}
		host = strings.TrimSuffix(host, "/")
		if !seen[host] {
			seen[host] = true
			hosts = append(hosts, host)
		}
	}
	return hosts
}

func checkDomainCount(kind string, list []string) error {
	limit := 1000
	if kind == "business" {
		limit = 300
	}
	if len(list) == 0 || len(list) > limit {
		return fmt.Errorf("%w：请提交 1 至 %d 个域名", ErrDomainInvalid, limit)
	}
	return nil
}

func validateDomains(kind string, list []string) error {
	if err := checkDomainCount(kind, list); err != nil {
		return err
	}
	for _, d := range list {
		if !validComponentDomain(kind, strings.ToLower(d)) {
			return fmt.Errorf("%w：请检查裸域名格式和端口", ErrDomainInvalid)
		}
	}
	return nil
}

func (s *Service) ComponentDomains(ctx context.Context, kind string, in ComponentDomainChange) (*wxopen.ComponentDomains, error) {
	if (kind != "server" && kind != "business") || !ValidDomainAction(in.Action) {
		return nil, ErrDomainInvalid
	}
	var out *wxopen.ComponentDomains
	err := s.withDomainLock(ctx, func(ctx context.Context, token string) error {
		if in.Action != "get" {
			if in.IncludePublished == nil {
				return ErrDomainInvalid
			}
			in.Domains = componentHosts(kind, in.Domains)
			if err := validateDomains(kind, in.Domains); err != nil {
				return err
			}
			in.Domains = domainSet(in.Domains)
		}
		current, err := s.readDomains(ctx, token, kind)
		if err != nil {
			return err
		}
		if in.Action == "get" {
			out = current
			return nil
		}
		both := *in.IncludePublished
		if current.Testing == nil || both && current.Published == nil {
			return ErrDomainConflict
		}
		if in.Action == "set" && !matchesDomains(*current, in.Expected, both) {
			return ErrDomainConflict
		}
		change := func(list []string) []string {
			switch in.Action {
			case "add":
				return domainSet(slices.Concat(list, in.Domains))
			case "delete":
				return slices.DeleteFunc(domainSet(list), func(d string) bool { _, found := slices.BinarySearch(in.Domains, d); return found })
			default:
				return in.Domains
			}
		}
		target := wxopen.ComponentDomains{Testing: change(current.Testing)}
		if both {
			target.Published = change(current.Published)
		}
		if in.Action == "add" {
			if err := checkDomainCount(kind, target.Testing); err != nil {
				return err
			}
			if both {
				if err := checkDomainCount(kind, target.Published); err != nil {
					return err
				}
			}
		}
		if matchesDomains(*current, target, both) {
			out = current
			return nil
		}
		out, err = s.writeDomains(ctx, token, kind, in.Action, in.Domains, target)
		return err
	})
	return out, err
}

func redactInvalid(list []string, token string) {
	for i, d := range list {
		list[i] = strings.ReplaceAll(d, token, "***")
	}
}

func domainAPIError(err error, token string, out *wxopen.ComponentDomains) error {
	var api *wxopen.APIError
	if !errors.As(err, &api) {
		return errors.New("微信接口请求失败，请稍后刷新")
	}
	msg := api.ErrMsg
	if out != nil && len(out.Invalid) > 0 {
		msg += "，无效域名：" + strings.Join(out.Invalid, "、")
	}
	return &wxopen.APIError{ErrCode: api.ErrCode, ErrMsg: strings.ReplaceAll(msg, token, "***")}
}

func (s *Service) readDomains(ctx context.Context, token, kind string) (*wxopen.ComponentDomains, error) {
	out, err := s.d.Wx.ModifyComponentDomains(ctx, token, kind, "get", nil, false)
	if err != nil {
		return nil, domainAPIError(err, token, out)
	}
	out.Testing = componentHosts(kind, out.Testing)
	out.Published = componentHosts(kind, out.Published)
	redactInvalid(out.Invalid, token)
	return out, nil
}

// target.Published 为 nil 表示仅修改测试版。
func (s *Service) writeDomains(ctx context.Context, token, kind, action string, domains []string, target wxopen.ComponentDomains) (*wxopen.ComponentDomains, error) {
	both := target.Published != nil
	written, err := s.d.Wx.ModifyComponentDomains(ctx, token, kind, action, domains, both)
	if err != nil {
		var api *wxopen.APIError
		if errors.As(err, &api) {
			return nil, domainAPIError(err, token, written)
		}
		return nil, fmt.Errorf("%w：未收到微信确认", ErrDomainUnknown)
	}
	redactInvalid(written.Invalid, token)
	after, err := s.readDomains(ctx, token, kind)
	if err != nil {
		reason := fmt.Sprintf("回读失败，%v", err)
		if len(written.Invalid) > 0 {
			reason += "，无效域名 " + strings.Join(written.Invalid, "、")
		}
		return nil, fmt.Errorf("%w：%s", ErrDomainUnknown, reason)
	}
	if len(written.Invalid) > 0 {
		after.Invalid = written.Invalid
	}
	if len(after.Invalid) > 0 {
		return after, fmt.Errorf("%w：无效域名 %s", ErrDomainUnknown, strings.Join(after.Invalid, "、"))
	}
	if !matchesDomains(*after, target, both) {
		return after, fmt.Errorf("%w：微信回读版本缺失或与预期不符", ErrDomainUnknown)
	}
	return after, nil
}

func (s *Service) PublishComponentDomains(ctx context.Context, in PublishInput) (*PublishResult, error) {
	out := new(PublishResult)
	steps := []struct {
		kind     string
		expected wxopen.ComponentDomains
		result   *DomainPublishResult
	}{{"server", in.Server, &out.Server}, {"business", in.Business, &out.Business}}
	err := s.withDomainLock(ctx, func(ctx context.Context, token string) error {
		// 两类都通过快照和覆盖校验后才允许第一次写入。
		for _, step := range steps {
			current, err := s.readDomains(ctx, token, step.kind)
			if err != nil {
				return err
			}
			if !matchesDomains(*current, step.expected, true) {
				return ErrDomainConflict
			}
			r := step.result
			r.Snapshot = current
			r.Status = "not_run"
			if slices.Equal(domainSet(current.Testing), domainSet(current.Published)) {
				r.Status = "unchanged"
				continue
			}
			if err := validateDomains(step.kind, current.Testing); err != nil {
				return err
			}
		}
		for _, step := range steps {
			r := step.result
			if r.Status == "unchanged" {
				continue
			}
			target := r.Snapshot.Testing
			after, err := s.writeDomains(ctx, token, step.kind, "set", target, wxopen.ComponentDomains{Testing: target, Published: target})
			if err != nil {
				r.Status = "failed"
				if errors.Is(err, ErrDomainUnknown) {
					r.Status = "unknown"
					r.Snapshot = after
				}
				r.Message = err.Error()
				break
			}
			r.Status = "published"
			r.Snapshot = after
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
