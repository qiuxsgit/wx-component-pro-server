package userapi

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
)

var oaHex = regexp.MustCompile(`^[a-f0-9]{64}$`)

type oaGrant struct {
	TenantID, AppID, Page, State, Challenge string
	Issuer, Audience, Binding, Session      string
}

func oaHash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func validOAPage(page, app string) bool {
	switch page {
	case "workspace", "workspace/topics", "workspace/calendar":
		return app == ""
	case "overview", "docs", "access-keys", "menu", "mini-links", "auto-reply", "subscription-notices", "template-messages", "editor", "fans", "analytics",
		"content/drafts", "content/wechat-drafts", "content/materials", "content/records", "content/settings":
		return keyIdentifier.MatchString(app)
	}
	return false
}

func (a *API) issueOA(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	origins, err := a.deps.OA.Origins(c.Request.Context())
	if err != nil {
		fail(c, err)
		return
	}
	if !origins.ValidForOA() || c.GetHeader("Origin") != origins.Console || c.GetHeader("X-Workspace-Request") != "1" {
		fail(c, tenant.ErrForbidden)
		return
	}
	app, accountRoute := c.Params.Get("appid")
	var in struct{ Page, State, Challenge string }
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1024)
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	if c.Request.URL.RawQuery != "" || c.Request.URL.ForceQuery || c.ContentType() != "application/json" ||
		decoder.Decode(&in) != nil || decoder.Decode(new(json.RawMessage)) != io.EOF ||
		!oaHex.MatchString(in.State) || !oaHex.MatchString(in.Challenge) || accountRoute && app == "" || !validOAPage(in.Page, app) {
		httpx.ErrorL(c, 400, "公众号工作台登录请求无效")
		return
	}
	ctx := c.Request.Context()
	var binding string
	if app != "" {
		binding, err = a.oaBinding(ctx, tenantID(c), app, "")
		if err != nil {
			fail(c, err)
			return
		}
	}
	session, err := c.Cookie(usersession.CookieName)
	if err != nil {
		fail(c, usersession.ErrNoSession)
		return
	}
	count, err := a.deps.Cache.IncrWithTTL(ctx, "wxcp:oa-issue:"+oaHash(session)+":"+time.Now().UTC().Format("200601021504"), time.Minute)
	if err != nil {
		fail(c, err)
		return
	}
	if count > 60 {
		httpx.ErrorL(c, 429, "请稍后再进入公众号工作台")
		return
	}
	grant := oaGrant{TenantID: c.Param("tid"), AppID: app, Page: in.Page, State: in.State, Challenge: in.Challenge, Audience: origins.OA, Issuer: origins.Console, Binding: binding, Session: session}
	raw, err := json.Marshal(grant)
	if err != nil {
		fail(c, err)
		return
	}
	var random [32]byte
	rand.Read(random[:])
	code := hex.EncodeToString(random[:])
	if err := a.deps.Cache.Set(ctx, "wxcp:oa-grant:"+oaHash(code), string(raw), time.Minute); err != nil {
		fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"code": code})
}

// Only the signed OA service can consume a grant. No console cookie crosses the service boundary.
func (a *API) redeemOA(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var in struct {
		oaScope
		Page, State, Verifier, Code string
		View                        json.RawMessage `json:"view"`
	}
	if !a.readOARequest(c, &in) {
		return
	}
	tid, ok := positiveID(in.TenantID)
	if !ok || in.View != nil || !validOAPage(in.Page, in.AppID) || !oaHex.MatchString(in.Code) || !oaHex.MatchString(in.Verifier) {
		fail(c, tenant.ErrForbidden)
		return
	}
	ctx := c.Request.Context()
	origins, err := a.deps.OA.Origins(ctx)
	if err != nil {
		fail(c, err)
		return
	}
	if !origins.ValidForOA() {
		fail(c, tenant.ErrForbidden)
		return
	}
	raw, found, err := a.deps.Cache.GetDel(ctx, "wxcp:oa-grant:"+oaHash(in.Code))
	if err != nil {
		fail(c, err)
		return
	}
	var grant oaGrant
	if !found || json.Unmarshal([]byte(raw), &grant) != nil || grant.Issuer != origins.Console || grant.Audience != origins.OA || grant.TenantID != in.TenantID || grant.AppID != in.AppID || grant.Page != in.Page || grant.State != in.State || grant.Challenge != oaHash(in.Verifier) {
		fail(c, tenant.ErrForbidden)
		return
	}
	row, err := a.resolveUser(ctx, grant.Session)
	if err != nil {
		fail(c, err)
		return
	}
	if err := a.authorizeTenantApp(c, tid, row.ID, PermMember, in.AppID); err != nil {
		fail(c, err)
		return
	}
	if in.AppID != "" {
		if _, err := a.oaBinding(ctx, tid, in.AppID, grant.Binding); err != nil {
			fail(c, err)
			return
		}
	}
	ref, err := a.oaReference(ctx, origins, grant.Session)
	if err != nil {
		fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"session": ref, "session_max_age": int(usersession.TTL.Seconds())})
}

// The first half selects one slot per console session and audience. Its random
// second half changes on expiry. Concurrent tabs share only a live generation.
func (a *API) oaReference(ctx context.Context, origins platformsetting.ConsoleOrigins, session string) (string, error) {
	mac := hmac.New(sha256.New, []byte(a.deps.OA.Secret))
	mac.Write([]byte("oa-session\x00" + origins.OA + "\x00" + session))
	slot := hex.EncodeToString(mac.Sum(nil)[:16])
	key := oaRefKey(origins, slot)
	for range 3 {
		value, exists, err := a.deps.Cache.Get(ctx, key)
		if err != nil {
			return "", err
		}
		if exists {
			parent, generation, ok := strings.Cut(value, ":")
			if !ok || parent != session || !oaHex.MatchString(slot+generation) {
				return "", errors.New("invalid OA session reference")
			}
			refreshed, err := a.deps.Cache.RefreshIfEqual(ctx, key, value, usersession.TTL)
			if err != nil {
				return "", err
			}
			if refreshed {
				return slot + generation, nil
			}
			continue
		}
		var nonce [16]byte
		rand.Read(nonce[:])
		generation := hex.EncodeToString(nonce[:])
		created, err := a.deps.Cache.SetNX(ctx, key, session+":"+generation, usersession.TTL)
		if err != nil {
			return "", err
		}
		if created {
			return slot + generation, nil
		}
	}
	return "", errors.New("concurrent OA session renewal")
}

func oaRefKey(origins platformsetting.ConsoleOrigins, ref string) string {
	return "wxcp:oa-ref:" + oaHash(origins.Console+"\x00"+origins.OA+"\x00"+ref[:32])
}
