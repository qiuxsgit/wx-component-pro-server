package projectmcp

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/analytics"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaclient"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type Services struct {
	Analytics        *analytics.Service
	AgencyAds        func(context.Context) (bool, error)
	OA               *oaclient.Client
	Cache            cache.Cache
	Origins          func(context.Context) (platformsetting.ConsoleOrigins, error)
	MP               func(context.Context) (*mpdev.Service, error)
	MiniApp          func(context.Context, PendingAction, string) (any, error)
	TemplateProjects *mpdev.TemplateProjectRepository
}
type arguments struct {
	AppID     string `json:"appid"`
	DraftID   string `json:"draft_id"`
	Revision  string `json:"revision"`
	ProjectID int64  `json:"project_id,string"`
	AccountID int64  `json:"account_id,string"`
	Limit     int
	Offset    int
	Filter    string
	BeforeID  int64 `json:"before_id,string"`
	BeforeAt  int64 `json:"before_at"`
	Privacy   int   `json:"privacy_ver"`
}

func (d Services) handler(s *project.Store, logs *oplog.Repository, i project.Identity, a access, name, requestID string) sdk.ToolHandler {
	return func(ctx context.Context, r *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		raw := r.Params.Arguments
		var in arguments
		if len(raw) == 0 {
			raw = json.RawMessage("{}")
		}
		var t target
		var value any
		var err error
		_, stats := statTools[name]
		if stats {
			var q statQuery
			q, err = a.statRequest(name, raw)
			if err == nil {
				value, err = d.queryStats(ctx, s, i, q)
				if err == nil {
					t.AppID = q.filter.AppID
				}
			}
		} else {
			_, err = parseExtra(name, raw)
			if json.Unmarshal(raw, &in) != nil || in.Limit < 0 || in.Limit > 50 || in.Offset < 0 || in.Offset > 1000000 || in.Privacy < 0 || in.Privacy > 2 {
				err = project.ErrInput
			}
			if in.Limit == 0 {
				in.Limit = 20
			}
			t, _ = a.account(in.AppID)
			if err == nil {
				err = a.authorizeArgs(name, t, raw)
			}
		}
		if err == nil && !stats {
			switch {
			case name == "get_mcp_operation_result":
				value, err = d.result(ctx, i, a, raw)
			case strings.HasPrefix(grantFor(name), "key."):
				value, err = d.keyOperation(ctx, s, i, a, name, raw)
			case name == "list_mp_drafts" || a.direct(name):
				if d.MiniApp == nil {
					err = operationError("MP_UNAVAILABLE")
					break
				}
				value, err = d.MiniApp(ctx, PendingAction{Actor: i.Actor, TokenID: i.ID, TokenVersion: i.Version, Tool: name, AppID: t.AppID, Binding: t.Binding, Arguments: raw}, requestID)
			case slices.Contains(approvalTools, name):
				value, err = d.request(ctx, i, t, name, raw)
			case name == "create_project" || name == "update_project":
				value, err = projectChange(ctx, s, i, name, raw)
			case name == "get_mp_trial_qrcode":
				value, err = d.qrcode(ctx, t.AppID, raw)
			case remoteOA(grantFor(name)):
				value, err = d.oaCall(ctx, i, t, name, raw, in, requestID)
			default:
				value, err = d.query(ctx, s, i, a, name, t, in)
			}
		}
		rec := oplog.Record{Actor: oplog.Actor{Type: oplog.ActorTenant, ID: i.UserID, Name: account.MaskPhone(i.Phone)}, Target: oplog.Target{TenantID: &i.TenantID, AppID: t.AppID}, Action: "mcp." + name, RequestID: requestID, CreatedAt: time.Now(), Detail: map[string]any{"source": "mcp", "token_id": strconv.FormatInt(i.ID, 10), "token_name": i.Name}}
		if id, e := strconv.ParseInt(in.DraftID, 10, 64); e == nil && id > 0 {
			rec.Detail["draft_id"] = strconv.FormatInt(id, 10)
		}
		if err == nil {
			rec.Result = oplog.ResultSuccess
			if change, ok := value.(KeyChangeResult); ok {
				rec.Detail["change"] = change.AuditDetail
			}
		}
		if SupportsDirectMP(name) || name == "list_mp_drafts" {
			rec.Detail["mode"] = "confirmation"
			if a.direct(name) {
				rec.Detail["mode"] = "direct"
			} else if name == "list_mp_drafts" {
				rec.Detail["mode"] = "read"
			}
			if RecordMP(rec.Detail, raw, value) {
				rec.Result = oplog.ResultFailure
			}
		}
		auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		if e := logs.Append(auditCtx, rec); e != nil {
			return nil, errors.New("AUDIT_UNAVAILABLE")
		}
		result := &sdk.CallToolResult{IsError: rec.Result == oplog.ResultFailure}
		if err != nil {
			var failure operationError
			code := "OPERATION_FAILED"
			switch {
			case errors.As(err, &failure):
				code = string(failure)
			case errors.Is(err, project.ErrConflict), errors.Is(err, tenant.ErrKeyConflict), errors.Is(err, tenant.ErrKeyPolicyConflict):
				code = "VERSION_OR_NAME_CONFLICT"
			case errors.Is(err, project.ErrInput), errors.Is(err, tenant.ErrKeyBinding), errors.Is(err, tenant.ErrKeyDocument), errors.Is(err, tenant.ErrKeyAccount):
				code = "INVALID_ARGUMENTS"
			case errors.Is(err, tenant.ErrForbidden), errors.Is(err, tenant.ErrNotFound) && strings.HasPrefix(grantFor(name), "key."):
				code = "FORBIDDEN"
			}
			result.Content = []sdk.Content{&sdk.TextContent{Text: code}}
			return result, nil
		}
		if image, ok := value.(*sdk.ImageContent); ok {
			result.Content = []sdk.Content{image}
			return result, nil
		}
		data, e := json.Marshal(value)
		if e != nil {
			return nil, e
		}
		result.Content = []sdk.Content{&sdk.TextContent{Text: string(data)}}
		return result, nil
	}
}

type operationError string

func (e operationError) Error() string { return string(e) }

type confirmation struct {
	TenantID, UserID, TokenID         int64
	Version                           int
	AppID, Binding, DraftID, Revision string
}

func (c confirmation) matches(i project.Identity, app, binding, draft, revision string) bool {
	return c == (confirmation{i.TenantID, i.UserID, i.ID, i.Version, app, binding, draft, revision})
}

const approvalPrefix = "wxcp:mcp:oa:push:"

func (d Services) oaCall(ctx context.Context, i project.Identity, t target, name string, raw json.RawMessage, in arguments, requestID string) (any, error) {
	return d.sendOA(ctx, i, t, name, raw, in, requestID, false)
}

func (d Services) sendOA(ctx context.Context, i project.Identity, t target, name string, raw json.RawMessage, in arguments, requestID string, approved bool) (any, error) {
	if slices.Contains(approvalTools, name) != approved || d.OA == nil {
		return nil, tenant.ErrForbidden
	}
	origins, err := d.Origins(ctx)
	if err != nil || !origins.ValidForOA() {
		return nil, operationError("OA_UNAVAILABLE")
	}
	var reply struct {
		Data  json.RawMessage `json:"data"`
		Error string          `json:"error"`
	}
	err = d.OA.MCP(ctx, map[string]any{"tenant_id": strconv.FormatInt(i.TenantID, 10), "user_id": strconv.FormatInt(i.UserID, 10), "token_id": strconv.FormatInt(i.ID, 10), "version": i.Version, "appid": t.AppID, "binding": t.Binding, "tool": name, "arguments": raw, "request_id": requestID, "approved": approved}, &reply)
	if err != nil {
		return nil, operationError("OA_UNAVAILABLE")
	}
	if reply.Error != "" {
		return nil, operationError(reply.Error)
	}
	editor := fmt.Sprintf("%s/tenants/%d/authorizers/%s/editor", origins.OA, i.TenantID, url.PathEscape(t.AppID))
	if name == "push_platform_draft" {
		ticket := rand.Text()
		c := confirmation{i.TenantID, i.UserID, i.ID, i.Version, t.AppID, t.Binding, in.DraftID, in.Revision}
		data, err := json.Marshal(c)
		if err != nil {
			return nil, err
		}
		if err = d.Cache.Set(ctx, approvalPrefix+ticket, string(data), 10*time.Minute); err != nil {
			return nil, err
		}
		params := url.Values{"draft_id": {in.DraftID}, "mcp_push": {ticket}, "mcp_revision": {in.Revision}}
		return map[string]any{"state": "confirmation_required", "preview": reply.Data, "confirm_url": editor + "?" + params.Encode(), "expires_in": 600}, nil
	}
	if strings.Contains(name, "platform") || name == "import_wechat_draft" {
		var result map[string]json.RawMessage
		if json.Unmarshal(reply.Data, &result) == nil && result["id"] != nil {
			var id string
			if json.Unmarshal(result["id"], &id) == nil {
				result["editor_url"], _ = json.Marshal(editor + "?draft_id=" + url.QueryEscape(id))
			}
			return result, nil
		}
	}
	return reply.Data, nil
}

// CheckOA repeats the live grant check on signed OA calls, including delayed approvals.
func CheckOA(ctx context.Context, s *project.Store, id int64, version int, actor project.Actor, app, binding, name string) error {
	i, err := s.TokenIdentity(ctx, id)
	if err != nil {
		return err
	}
	if i.Version != version || i.Actor != actor || !remoteOA(grantFor(name)) {
		return tenant.ErrForbidden
	}
	a, err := loadAccess(ctx, s, i, true)
	if err != nil {
		return err
	}
	t, ok := a.account(app)
	if !ok || t.Binding != binding || !a.allowed(name, t) {
		return tenant.ErrForbidden
	}
	return nil
}
func ConfirmPush(ctx context.Context, s *project.Store, mc cache.Cache, actor project.Actor, app, binding, ticket, draft, revision string) error {
	raw, ok, err := mc.GetDel(ctx, approvalPrefix+ticket)
	if err != nil {
		return err
	}
	var c confirmation
	if !ok || json.Unmarshal([]byte(raw), &c) != nil || !c.matches(project.Identity{Actor: actor, Token: project.Token{ID: c.TokenID, Version: c.Version}}, app, binding, draft, revision) {
		return tenant.ErrForbidden
	}
	return CheckOA(ctx, s, c.TokenID, c.Version, actor, app, binding, "push_platform_draft")
}

func (d Services) qrcode(ctx context.Context, app string, raw json.RawMessage) (*sdk.ImageContent, error) {
	var input struct {
		Path string `json:"path"`
	}
	if json.Unmarshal(raw, &input) != nil {
		return nil, project.ErrInput
	}
	svc, err := d.MP(ctx)
	if err != nil {
		return nil, err
	}
	data, kind, err := svc.QRCode(ctx, app, input.Path)
	if err != nil {
		return nil, err
	}
	return &sdk.ImageContent{MIMEType: kind, Data: data}, nil
}
