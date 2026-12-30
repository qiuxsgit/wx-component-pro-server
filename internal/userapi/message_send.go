package userapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-common/accesskey"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaclient"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type sendInput struct {
	AppID string `json:"appid"`
	Kind  string `json:"kind"`
	mpdev.SubscribeMessage
	URL         string `json:"url"`
	MiniProgram *struct {
		AppID    string `json:"appid"`
		PagePath string `json:"pagepath"`
	} `json:"miniprogram"`
}

var (
	sendField = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]*$`)
	sendID    = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
)

// 标准结构体解码会合并重名键、忽略大小写。逐层检查原始对象，拒绝歧义。
func messageFields(raw []byte) map[string]json.RawMessage {
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return nil
	}
	obj := map[string]json.RawMessage{}
	for d.More() {
		tok, err := d.Token()
		key, ok := tok.(string)
		var val json.RawMessage
		if err != nil || !ok || obj[key] != nil || d.Decode(&val) != nil || string(val) == "null" {
			return nil
		}
		obj[key] = val
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim('}') || d.Decode(new(any)) != io.EOF {
		return nil
	}
	return obj
}

func (in *sendInput) parse(body []byte) bool {
	if json.Unmarshal(body, in) != nil || !keyIdentifier.MatchString(in.AppID) || !sendID.MatchString(in.ToUser) || !sendID.MatchString(in.TemplateID) {
		return false
	}
	mp := in.Kind == "mp_subscribe"
	if !mp && in.Kind != "oa_subscribe" && in.Kind != "oa_template" {
		return false
	}
	fields := messageFields(body)
	if fields == nil {
		return false
	}
	for k := range fields {
		switch k {
		case "appid", "kind", "touser", "template_id", "data":
		case "page", "lang", "miniprogram_state":
			if !mp {
				return false
			}
		case "url", "miniprogram":
			if mp {
				return false
			}
		default:
			return false
		}
	}
	if in.MiniProgram != nil {
		target := messageFields(fields["miniprogram"])
		if fields["url"] != nil || len(target) != 2 || target["appid"] == nil || target["pagepath"] == nil || !keyIdentifier.MatchString(in.MiniProgram.AppID) || in.MiniProgram.PagePath == "" {
			return false
		}
	}
	data := messageFields(fields["data"])
	if len(data) == 0 {
		return false
	}
	for name, raw := range data {
		value := messageFields(raw)
		if !sendField.MatchString(name) || len(value) != 1 || value["value"] == nil || strings.TrimSpace(in.Data[name].Value) == "" {
			return false
		}
	}
	return true
}

func (a *API) sendMessage(c *gin.Context) {
	sig, err := accesskey.Parse(c.Request.Header, time.Now())
	if err != nil {
		httpx.ErrorL(c, 401, "请提供有效的签名和时间戳")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 2<<20))
	var in sendInput
	if err != nil || c.ContentType() != "application/json" || c.Request.URL.RawQuery != "" || c.Request.URL.ForceQuery || !in.parse(body) {
		httpx.ErrorL(c, 400, "请仅在 JSON 正文中提供有效的通知参数")
		return
	}
	ctx := c.Request.Context()
	id, tid, enc, err := a.deps.AccessKeys.CheckMessageKey(ctx, sig.Key, in.AppID, in.Kind)
	if errors.Is(err, tenant.ErrForbidden) {
		httpx.ErrorS(c, httpx.SubForbidden, "请核对密钥有效期、代发开关及账号授权范围")
		return
	}
	if err != nil {
		httpx.ErrorS(c, 50200, "暂时无法核对密钥授权，请稍后重试")
		return
	}
	if !a.verifyAccessKey(c, sig, body, enc) {
		return
	}
	oplog.SetActor(c, oplog.Actor{Type: oplog.ActorAccessKey, ID: id})
	oplog.SetTarget(c, oplog.Target{TenantID: &tid, AppID: in.AppID})
	var data any
	var code, wx int
	var hint string
	if in.Kind == "mp_subscribe" {
		data, err = a.sendMP(c, in, tid, id)
		if err != nil {
			code, hint = adminapi.SubscribeFailure(err)
			var api *wxopen.APIError
			if errors.As(err, &api) {
				wx = api.ErrCode
			}
		}
	} else {
		out, err := a.sendOA(c, in, tid, id)
		data, wx = out.Data, out.ErrCode
		if errors.Is(err, tenant.ErrForbidden) {
			code, hint = httpx.SubForbidden, "请核对账号归属与密钥授权范围"
		} else if err != nil {
			code, hint = oaclient.MessageFailure(err)
		}
	}
	adminapi.MessageAudit(c, in.Kind, "send", in.TemplateID, code, wx)
	if code != 0 {
		httpx.ErrorS(c, code, hint)
		return
	}
	httpx.OK(c, data)
}

func (a *API) sendMP(c *gin.Context, in sendInput, tid, id int64) (mpdev.MessageResult, error) {
	ctx, store := c.Request.Context(), a.deps.AccessKeys
	snapshot, err := store.KeyMessageTarget(ctx, tid, id, in.AppID)
	if err != nil {
		return mpdev.MessageResult{}, err
	}
	svc, err := a.deps.MPDev(ctx)
	if err != nil {
		return mpdev.MessageResult{}, err
	}
	return svc.SendSubscribeMessage(ctx, in.AppID, in.SubscribeMessage, func() error {
		if err := store.CheckMessageKeyID(ctx, tid, id, in.AppID, in.Kind); err != nil {
			return err
		}
		return store.CheckKeyMessageTarget(ctx, tid, id, in.AppID, snapshot.Ownership)
	})
}

func (a *API) sendOA(c *gin.Context, in sendInput, tid, id int64) (oaclient.MessageResult, error) {
	ctx := c.Request.Context()
	binding, err := a.deps.OA.Profiles.OABinding(ctx, tid, in.AppID)
	if errors.Is(err, authorizer.ErrNotFound) {
		return oaclient.MessageResult{}, tenant.ErrForbidden
	}
	if err != nil {
		return oaclient.MessageResult{}, err
	}
	req := oaclient.MessageRequest{TenantID: tid, ActorID: id, Source: "access_key", Kind: in.Kind, Action: "send", AppID: in.AppID, Binding: binding}
	payload := gin.H{"touser": in.ToUser, "template_id": in.TemplateID, "data": in.Data}
	if mp := in.MiniProgram; mp != nil {
		target, err := a.deps.AccessKeys.KeyMessageTarget(ctx, tid, id, mp.AppID)
		if err != nil {
			return oaclient.MessageResult{}, err
		}
		req.TargetOwnership = target.Ownership
		payload["miniprogram"] = mp
	} else if in.URL != "" {
		payload["url"] = in.URL
	}
	req.Payload, _ = json.Marshal(payload)
	return a.deps.OAMessages.Messages(ctx, req)
}
