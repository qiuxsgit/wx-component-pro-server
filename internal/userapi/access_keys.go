package userapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-common/accesskey"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tokenaudit"
)

type AccessKeyStore interface {
	KeyPolicyStore
	ListAccessKeys(context.Context, int64) ([]tenant.AccessKey, error)
	SaveAccessKey(context.Context, int64, *tenant.AccessKey, string) error
	RevokeAccessKey(context.Context, int64, int64) error
	CheckCode2SessionKey(context.Context, string, string) (int64, int64, string, error)
	CheckMessageKey(context.Context, string, string, string) (int64, int64, string, error)
	CheckMessageKeyID(context.Context, int64, int64, string, string) error
	CheckKeyAction(context.Context, int64, int64, string, tenant.KeyAction) error
	KeyMessageTarget(context.Context, int64, int64, string) (tenant.MessageTarget, error)
	CheckKeyMessageTarget(context.Context, int64, int64, string, string) error
	CheckUnionIDKey(context.Context, string, string) (int64, int64, string, error)
	CheckAccessKey(context.Context, string, string) (int64, string, error)
}

var keyIdentifier = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

func (a *API) registerAccessKeys(g, protected *gin.RouterGroup) {
	a.registerKeyPolicies(protected)
	const base = "/tenants/:tid/access-keys"
	const perm = tenantperm.AccessKeyManage
	a.reg(protected, "GET", base, perm, "", a.listAccessKeys)
	a.reg(protected, "POST", base, perm, "access_key.create", a.saveAccessKey)
	a.reg(protected, "PUT", base+"/:id", perm, "access_key.update", a.saveAccessKey)
	a.reg(protected, "POST", base+"/:id/revoke", perm, "access_key.revoke", a.revokeAccessKey)
	// 机器调用独立认证，不接受工作台 Cookie 代替密钥。
	g.POST("/integration/authorizer-access-token", a.exchangeAccessKey)
	g.POST("/integration/code2session", a.exchangeLoginCode)
	g.POST("/integration/unionid", a.lookupUnionID)
	g.POST("/integration/messages/send", append(a.audited("integration.messages.send"), a.sendMessage)...)
}

func (a *API) listAccessKeys(c *gin.Context) {
	ctx, store := c.Request.Context(), a.deps.AccessKeys
	enabled, err := store.KeyPoliciesEnabled(ctx)
	if err != nil {
		fail(c, err)
		return
	}
	if !enabled {
		keys, err := store.ListAccessKeys(ctx, tenantID(c))
		if err != nil {
			fail(c, err)
			return
		}
		// 切换为单向操作。旧列表读取期间若已启用策略，丢弃旧投影并按新模式重读。
		enabled, err = store.KeyPoliciesEnabled(ctx)
		if err != nil {
			fail(c, err)
			return
		}
		if !enabled {
			httpx.OK(c, gin.H{"items": keys})
			return
		}
	}
	catalog, err := store.KeyCatalog(ctx, workspaceKeyActor(c))
	if err != nil {
		fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"policies_enabled": true, "items": catalog.Keys})
}

func (a *API) issueWorkspaceKey(c *gin.Context, public []byte) (string, string, []byte, bool) {
	key, secret, serverPublic, err := accesskey.Issue(public)
	if errors.Is(err, accesskey.ErrPublicKey) {
		httpx.ErrorL(c, 400, "创建密钥需要有效的 P-256 临时公钥")
		return "", "", nil, false
	}
	if err != nil {
		fail(c, err)
		return "", "", nil, false
	}
	enc, err := a.deps.KeyBox.Seal(secret)
	if err != nil {
		fail(c, err)
		return "", "", nil, false
	}
	return key, enc, serverPublic, true
}

func (a *API) saveAccessKey(c *gin.Context) {
	enabled, err := a.deps.AccessKeys.KeyPoliciesEnabled(c.Request.Context())
	if err != nil {
		fail(c, err)
		return
	}
	if enabled {
		mode := "create"
		if c.Param("id") != "" {
			mode = "replace"
		}
		a.keyChange(mode)(c)
		return
	}
	var input struct {
		tenant.AccessKeyConfig
		ClientPublicKey []byte `json:"client_public_key"`
	}
	if c.GetHeader("X-Workspace-Request") != "1" || c.ShouldBindJSON(&input) != nil {
		httpx.ErrorL(c, 400, "请在工作台内提交完整的密钥配置")
		return
	}
	k := tenant.AccessKey{AccessKeyConfig: input.AccessKeyConfig}
	k.Name = strings.TrimSpace(k.Name)
	if k.Name == "" || utf8.RuneCountInString(k.Name) > 64 {
		httpx.ErrorL(c, 400, "请输入 1 至 64 个字符的密钥名称")
		return
	}
	if k.ExpiresAt != nil && !k.ExpiresAt.After(time.Now()) {
		httpx.ErrorL(c, 400, "过期时间须晚于当前时间")
		return
	}
	if len(k.AppIDs) == 0 || slices.ContainsFunc(k.AppIDs, func(app string) bool { return !keyIdentifier.MatchString(app) }) {
		httpx.ErrorL(c, 400, tenant.ErrKeyAccount.Error())
		return
	}
	slices.Sort(k.AppIDs)
	k.AppIDs = slices.Compact(k.AppIDs)
	var encrypted string
	var serverPublicKey []byte
	if c.Param("id") == "" {
		var ok bool
		k.Key, encrypted, serverPublicKey, ok = a.issueWorkspaceKey(c, input.ClientPublicKey)
		if !ok {
			return
		}
	} else {
		id, ok := parseID(c, c.Param("id"))
		if !ok {
			return
		}
		k.ID = id
	}
	if err := a.deps.AccessKeys.SaveAccessKey(c.Request.Context(), tenantID(c), &k, encrypted); err != nil {
		fail(c, err)
		return
	}
	oplog.SetDetail(c, gin.H{
		"key_id": strconv.FormatInt(k.ID, 10), "appids": k.AppIDs, "expires_at": k.ExpiresAt,
		"allow_unionid": k.AllowUnionID, "allow_code2session": k.AllowCode2Session,
		"allow_subscribe_send": k.AllowSubscribeSend, "allow_oa_subscribe_send": k.AllowOASubscribeSend,
		"allow_oa_template_send": k.AllowOATemplateSend,
	})
	if serverPublicKey != nil {
		httpx.Created(c, gin.H{"id": strconv.FormatInt(k.ID, 10), "access_key": k.Key, "server_public_key": serverPublicKey})
		return
	}
	httpx.NoData(c)
}

func (a *API) revokeAccessKey(c *gin.Context) {
	if c.GetHeader("X-Workspace-Request") != "1" {
		httpx.ErrorL(c, 400, "请在工作台内吊销密钥")
		return
	}
	id, ok := parseID(c, c.Param("id"))
	if !ok {
		return
	}
	oplog.SetDetail(c, gin.H{"key_id": c.Param("id")})
	if err := a.deps.AccessKeys.RevokeAccessKey(c.Request.Context(), tenantID(c), id); err != nil {
		fail(c, err)
		return
	}
	httpx.NoData(c)
}

func (a *API) exchangeAccessKey(c *gin.Context) {
	var in struct {
		AppID string `json:"appid"`
	}
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 4096))
	sig, parseErr := accesskey.Parse(c.Request.Header, time.Now())
	if errors.Is(parseErr, accesskey.ErrHeader) {
		httpx.ErrorL(c, 401, "请提供完整的 HMAC-SHA256 签名参数")
		return
	}
	if err != nil || c.Request.URL.RawQuery != "" || json.Unmarshal(body, &in) != nil || !keyIdentifier.MatchString(in.AppID) {
		httpx.ErrorL(c, 400, "请在 JSON 正文中提供有效的 appid")
		return
	}
	if parseErr != nil {
		httpx.ErrorL(c, 401, "请求时间戳无效或超出 5 分钟窗口")
		return
	}
	ctx := c.Request.Context()
	id, encrypted, err := a.deps.AccessKeys.CheckAccessKey(ctx, sig.Key, in.AppID)
	if err != nil {
		fail(c, err)
		return
	}
	if !a.verifyAccessKey(c, sig, body, encrypted) {
		return
	}
	audit := tokenaudit.Record{
		Caller: "access_key." + strconv.FormatInt(id, 10), CallerKind: tokenaudit.CallerDownstream,
		TokenKind: tokenaudit.TokenAuthorizer, TargetAppID: in.AppID, Action: tokenaudit.ActionIssue,
		ClientIP: c.ClientIP(), RequestID: httpx.RequestID(c),
	}
	defer func() {
		code, _, ok := httpx.Result(c)
		if !ok {
			audit.ResultCode = tokenaudit.ResultCodeUnknown
		} else if code != 200 {
			audit.ResultCode = code
		}
		a.deps.TokenAudit.Record(audit)
	}()
	token, err := a.deps.KeyTokens.Token(ctx, in.AppID)
	if err != nil {
		httpx.Fail(c, 502, "获取微信令牌失败，请检查账号授权后重试", fmt.Errorf("authorizer token unavailable (%T)", err))
		return
	}
	// 微信刷新可能耗时，期间可能发生吊销、范围变更或账号迁移。
	if _, _, err := a.deps.AccessKeys.CheckAccessKey(ctx, sig.Key, in.AppID); err != nil {
		fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"access_token": token})
}

func (a *API) verifyAccessKey(c *gin.Context, sig accesskey.Signature, body []byte, encrypted string) bool {
	ctx := c.Request.Context()
	secret, err := a.deps.KeyBox.Open(encrypted)
	if err != nil {
		httpx.Fail(c, 500, "暂时无法校验请求", fmt.Errorf("access key verification unavailable (%T)", err))
		return false
	}
	if !sig.Verify(c.Request, body, secret) {
		httpx.ErrorL(c, 401, "请求签名无效")
		return false
	}
	// 仅在验签成功后占用随机数。允许未来时间戳，去重须覆盖完整的双向时间窗口。
	fresh, err := a.deps.Cache.SetNX(ctx, "wxcp:aknonce:"+sig.Key+":"+sig.Nonce, "1", accesskey.NonceTTL)
	if err != nil {
		httpx.Fail(c, 500, "暂时无法校验请求", fmt.Errorf("access key verification unavailable (%T)", err))
		return false
	}
	if !fresh {
		httpx.ErrorL(c, 401, "请求已使用，请更换随机数并重新签名")
		return false
	}
	return true
}
