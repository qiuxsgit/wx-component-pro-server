package userapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/accesskey"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaclient"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/openaccount"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
	"github.com/gin-gonic/gin"
)

type UnionIDService interface {
	LookupMP(context.Context, openaccount.Scope, openaccount.Snapshot, string) (string, error)
	VerifyUnionID(context.Context, openaccount.Scope, openaccount.Snapshot) error
}

type OAUnionIDClient interface {
	UnionID(context.Context, oaclient.UnionIDRequest) (oaclient.UnionIDResult, error)
}

var unionOpenID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// 只接受两个指定字段。结构体解码会忽略键的大小写并覆盖重复字段。
func parseIntegrationPair(body []byte, field string) (app, id string, ok bool) {
	d := json.NewDecoder(bytes.NewReader(body))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return
	}
	for range 2 {
		key, err := d.Token()
		if err != nil {
			return
		}
		switch key {
		case "appid":
			if d.Decode(&app) != nil || !keyIdentifier.MatchString(app) {
				return
			}
		case field:
			if d.Decode(&id) != nil {
				return
			}
		default:
			return
		}
	}
	end, err := d.Token()
	return app, id, app != "" && id != "" && err == nil && end == json.Delim('}') && d.Decode(new(any)) == io.EOF
}

func (a *API) lookupUnionID(c *gin.Context) {
	sig, err := accesskey.Parse(c.Request.Header, time.Now())
	if err != nil {
		httpx.ErrorL(c, 401, "请提供有效的签名和时间戳")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 4096))
	app, id, ok := parseIntegrationPair(body, "openid")
	if err != nil || !ok || !unionOpenID.MatchString(id) || c.Request.URL.RawQuery != "" {
		httpx.ErrorL(c, 400, "请仅在 JSON 正文中提供有效的 appid 和 openid")
		return
	}
	ctx := c.Request.Context()
	keyID, tid, enc, err := a.deps.AccessKeys.CheckUnionIDKey(ctx, sig.Key, app)
	if err != nil {
		unionIDError(c, err)
		return
	}
	if !a.verifyAccessKey(c, sig, body, enc) {
		return
	}
	sc, err := a.deps.OpenAccounts.Resolve(ctx, app)
	if err != nil {
		unionIDError(c, err)
		return
	}
	if sc.TenantID != tid || sc.AppID != app {
		unionIDError(c, tenant.ErrForbidden)
		return
	}

	var before openaccount.Snapshot
	snap, err := a.deps.OpenAccounts.Apply(ctx, sc, openaccount.Change{Action: "refresh", AuditBefore: &before})
	if err != nil {
		unionIDError(c, err)
		return
	}
	if before.State != "unmanaged" && before != snap {
		unionIDError(c, openaccount.ErrChanged)
		return
	}
	data := gin.H{"appid": app, "openid": id, "open_appid": nil, "unionid": nil}
	switch {
	case snap.State == "unbound" && snap.BindingID != "" && snap.OpenAppID == "":
		data["reason"] = "unbound"
	case snap.State == "bound" && snap.BindingID != "" && snap.OpenAppID != "":
		uid, reason, err := a.readUnionID(ctx, sc, snap, id)
		if err != nil {
			unionIDError(c, err)
			return
		}
		data["open_appid"] = snap.OpenAppID
		if uid != "" {
			data["unionid"] = uid
		} else {
			data["reason"] = reason
		}
	default:
		unionIDError(c, openaccount.ErrChanged)
		return
	}
	if err := a.deps.UnionIDs.VerifyUnionID(ctx, sc, snap); err != nil {
		unionIDError(c, err)
		return
	}
	currentID, currentTenant, _, err := a.deps.AccessKeys.CheckUnionIDKey(ctx, sig.Key, app)
	if err != nil {
		unionIDError(c, err)
		return
	}
	if currentID != keyID || currentTenant != tid {
		unionIDError(c, tenant.ErrForbidden)
		return
	}
	httpx.OK(c, data)
}

func (a *API) readUnionID(ctx context.Context, sc openaccount.Scope, b openaccount.Snapshot, id string) (string, string, error) {
	p, err := a.deps.OA.Profiles.GetProfile(ctx, sc.AppID)
	if err != nil {
		return "", "", err
	}
	if p.AppID != sc.AppID || p.AuthStatus != 1 {
		return "", "", tenant.ErrForbidden
	}
	if p.AccountType == 2 {
		uid, err := a.deps.UnionIDs.LookupMP(ctx, sc, b, id)
		return uid, "login_required", err
	}
	if p.AccountType != 1 {
		return "", "", tenant.ErrForbidden
	}
	if a.deps.OAUnionID == nil {
		return "", "", openaccount.ErrUpstream
	}
	out, err := a.deps.OAUnionID.UnionID(ctx, oaclient.UnionIDRequest{TenantID: strconv.FormatInt(sc.TenantID, 10), AppID: sc.AppID, Ownership: sc.Ownership, BindingID: b.BindingID, OpenAppID: b.OpenAppID, OpenID: id})
	if err != nil {
		return "", "", err
	}
	switch out.Status {
	case "found":
		if out.UnionID != "" {
			return out.UnionID, "", nil
		}
	case "missing":
		return "", "authorization_required", nil
	case "forbidden":
		return "", "", tenant.ErrForbidden
	case "changed":
		return "", "", openaccount.ErrChanged
	case "conflict":
		return "", "", openaccount.ErrConflict
	}
	return "", "", openaccount.ErrUpstream
}

func unionIDError(c *gin.Context, err error) {
	var api *wxopen.APIError
	switch {
	case errors.Is(err, tenant.ErrForbidden), errors.Is(err, openaccount.ErrPermission), errors.As(err, &api) && api.ErrCode == 48001:
		httpx.ErrorL(c, 403, "没有查询权限")
	case errors.Is(err, openaccount.ErrConflict):
		httpx.ErrorL(c, 409, "微信身份信息冲突，请核实")
	case errors.Is(err, openaccount.ErrChanged), errors.Is(err, openaccount.ErrBusy):
		httpx.ErrorL(c, 409, "账号关系已变化或正在核实，请重试")
	default:
		httpx.Fail(c, 502, "暂时无法核实微信身份", openaccount.ErrUpstream)
	}
}
