package adminapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaclient"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

func (a *API) registerOAMessages(g *gin.RouterGroup) {
	for _, ch := range []struct {
		path, kind   string
		manage, send tenantperm.Key
	}{
		{"/subscription-notices", "oa_subscribe", tenantperm.OASubscribeManage, tenantperm.OASubscribeSend},
		{"/template-messages", "oa_template", tenantperm.OATemplateManage, tenantperm.OATemplateSend},
	} {
		group := g.Group(ch.path)
		handler := func(action string) gin.HandlerFunc {
			return func(c *gin.Context) { a.oaMessage(c, ch.kind, action) }
		}
		if ch.kind == "oa_subscribe" {
			for _, action := range []string{"categories", "public-templates", "keywords"} {
				group.GET("/"+action, handler(action))
			}
		}
		group.GET("/templates", handler("templates"))
		group.GET("/targets", handler("targets"))
		a.write(group, http.MethodPost, "/templates", string(ch.manage), handler("add"))
		a.write(group, http.MethodPost, "/templates/delete", string(ch.manage), handler("delete"))
		a.write(group, http.MethodPost, "/test-send", string(ch.send), handler("send"))
	}
}

func (a *API) oaMessage(c *gin.Context, kind, action string) {
	app, ok := appIDParam(c)
	if !ok {
		return
	}
	tid, err := strconv.ParseInt(c.Query("tenant_id"), 10, 64)
	if err != nil || tid <= 0 {
		httpx.ErrorL(c, 400, "请指定当前工作空间")
		return
	}
	ctx := c.Request.Context()
	binding, err := a.d.Profiles.OABinding(ctx, tid, app)
	if errors.Is(err, authorizer.ErrNotFound) {
		httpx.ErrorS(c, httpx.SubForbidden, "请核对服务号授权及工作空间归属")
		return
	}
	if err != nil {
		httpx.ErrorS(c, 50200, "暂时无法核对服务号归属，请稍后重试")
		return
	}
	oplog.SetTarget(c, oplog.Target{TenantID: &tid, AppID: app})
	req := oaclient.MessageRequest{TenantID: tid, AppID: app, Binding: binding, ActorID: adminsession.UserID(c), Source: "admin", Kind: kind, Action: action}
	if !oaPayload(c, &req) {
		httpx.ErrorL(c, 400, "请检查通知参数")
		return
	}
	out, err := a.d.OAMessages.Messages(ctx, req)
	var code int
	var hint string
	if err != nil {
		code, hint = oaclient.MessageFailure(err)
	}
	if c.Request.Method == http.MethodPost {
		id := out.TemplateID
		if action == "send" || action == "delete" {
			var body struct {
				ID string `json:"template_id"`
			}
			if json.Unmarshal(req.Payload, &body) == nil {
				id = body.ID
			}
		}
		if action == "send" {
			action = "test_send"
		}
		MessageAudit(c, kind, action, id, code, out.ErrCode)
	}
	if err != nil {
		httpx.ErrorS(c, code, hint)
		return
	}
	httpx.OK(c, out.Data)
}

// MessageFields 解析通知请求对象，拒绝重名键和 null 值。
func MessageFields(raw []byte) map[string]json.RawMessage {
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

func oaPayload(c *gin.Context, req *oaclient.MessageRequest) bool {
	switch req.Action {
	case "public-templates":
		category, e1 := strconv.Atoi(c.Query("category_id"))
		start, e2 := strconv.Atoi(c.DefaultQuery("start", "0"))
		limit, e3 := strconv.Atoi(c.DefaultQuery("limit", "20"))
		if e1 != nil || e2 != nil || e3 != nil {
			return false
		}
		req.Payload, _ = json.Marshal(gin.H{"category_id": category, "start": start, "limit": limit})
	case "keywords":
		req.Payload, _ = json.Marshal(gin.H{"tid": c.Query("tid")})
	case "add", "delete", "send":
		raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 2<<20))
		body := MessageFields(raw)
		if err != nil || body == nil || body["appid"] != nil || body["kind"] != nil {
			return false
		}
		if ownership, ok := body["target_ownership"]; ok {
			if req.Action != "send" || json.Unmarshal(ownership, &req.TargetOwnership) != nil || req.TargetOwnership == "" {
				return false
			}
			delete(body, "target_ownership")
		}
		req.Payload, _ = json.Marshal(body)
	default:
		req.Payload = json.RawMessage(`{}`)
	}
	return true
}

var templateIdentifier = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// MessageAudit 仅记录白名单字段，不保留发送正文、收件人或跳转参数。
func MessageAudit(c *gin.Context, kind, operation, id string, code, wx int) {
	detail := gin.H{"kind": kind, "operation": operation, "result": "accepted"}
	if templateIdentifier.MatchString(id) {
		detail["template_id"] = id
	}
	if code == httpx.SubMessageResultUnknown {
		detail["result"] = "unknown"
	} else if code != 0 {
		detail["result"] = "rejected"
	}
	if wx != 0 {
		detail["errcode"] = wx
	}
	oplog.SetDetail(c, detail)
}
