package userapi

import (
	"context"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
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

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tokenaudit"
)

type AccessKeyStore interface {
	ListAccessKeys(context.Context, int64) ([]tenant.AccessKey, error)
	SaveAccessKey(context.Context, int64, *tenant.AccessKey, string) error
	RevokeAccessKey(context.Context, int64, int64) error
	CheckAccessKey(context.Context, string, string) (int64, string, error)
}

const signatureWindow = 5 * time.Minute

var keyNonce = regexp.MustCompile(`^[0-9a-f]{32}$`)
var keyIdentifier = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

func (a *API) registerAccessKeys(g, protected *gin.RouterGroup) {
	const base = "/tenants/:tid/access-keys"
	const perm = tenantperm.AccessKeyManage
	a.reg(protected, "GET", base, perm, "", a.listAccessKeys)
	a.reg(protected, "POST", base, perm, "access_key.create", a.saveAccessKey)
	a.reg(protected, "PUT", base+"/:id", perm, "access_key.update", a.saveAccessKey)
	a.reg(protected, "POST", base+"/:id/revoke", perm, "access_key.revoke", a.revokeAccessKey)
	// 机器调用独立认证，使用令牌审计，不接受工作台 Cookie 代替密钥。
	g.POST("/integration/authorizer-access-token", a.exchangeAccessKey)
}

func (a *API) listAccessKeys(c *gin.Context) {
	keys, err := a.deps.AccessKeys.ListAccessKeys(c.Request.Context(), tenantID(c))
	if err != nil {
		fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"items": keys})
}

func (a *API) saveAccessKey(c *gin.Context) {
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
		peer, err := ecdh.P256().NewPublicKey(input.ClientPublicKey)
		if err != nil {
			httpx.ErrorL(c, 400, "创建密钥需要有效的 P-256 临时公钥")
			return
		}
		k.Key = "ak_" + rand.Text()
		serverPublicKey, encrypted, err = a.agreeAccessSecret(k.Key, peer)
		if err != nil {
			fail(c, err)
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
	oplog.SetDetail(c, gin.H{"key_id": strconv.FormatInt(k.ID, 10), "appids": k.AppIDs, "expires_at": k.ExpiresAt})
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

// 只交换一次性公钥。浏览器独立派生相同的 AccessSecret，服务端只保存密文。
func (a *API) agreeAccessSecret(key string, peer *ecdh.PublicKey) ([]byte, string, error) {
	private, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, "", err
	}
	shared, err := private.ECDH(peer)
	if err != nil {
		return nil, "", err
	}
	raw, err := hkdf.Key(sha256.New, shared, []byte(key), "wxcp-access-secret-v1", 32)
	if err != nil {
		return nil, "", err
	}
	encrypted, err := a.deps.KeyBox.Seal(base64.RawURLEncoding.EncodeToString(raw))
	return private.PublicKey().Bytes(), encrypted, err
}

func (a *API) exchangeAccessKey(c *gin.Context) {
	key, ts, nonce := c.GetHeader("X-Access-Key"), c.GetHeader("X-Timestamp"), c.GetHeader("X-Nonce")
	signature, err := hex.DecodeString(c.GetHeader("X-Signature"))
	if err != nil || len(signature) != sha256.Size || !strings.HasPrefix(key, "ak_") || !keyIdentifier.MatchString(key) || !keyNonce.MatchString(nonce) {
		httpx.ErrorL(c, 401, "请提供完整的 HMAC-SHA256 签名参数")
		return
	}
	var in struct {
		AppID string `json:"appid"`
	}
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 4096))
	if err != nil || c.Request.URL.RawQuery != "" || json.Unmarshal(body, &in) != nil || !keyIdentifier.MatchString(in.AppID) {
		httpx.ErrorL(c, 400, "请在 JSON 正文中提供有效的 appid")
		return
	}
	stamp, err := strconv.ParseInt(ts, 10, 64)
	now := time.Now()
	if err != nil || stamp < now.Add(-signatureWindow).Unix() || stamp > now.Add(signatureWindow).Unix() {
		httpx.ErrorL(c, 401, "请求时间戳无效或超出 5 分钟窗口")
		return
	}
	ctx := c.Request.Context()
	id, encrypted, err := a.deps.AccessKeys.CheckAccessKey(ctx, key, in.AppID)
	if err != nil {
		fail(c, err)
		return
	}
	secret, err := a.deps.KeyBox.Open(encrypted)
	if err != nil {
		fail(c, err)
		return
	}
	// 最后一段使用接收到的原始 JSON 字节，避免重新序列化导致签名不一致。
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strings.Join([]string{c.Request.Method, c.Request.URL.Path, key, ts, nonce, ""}, "\n")))
	mac.Write(body)
	if !hmac.Equal(signature, mac.Sum(nil)) {
		httpx.ErrorL(c, 401, "请求签名无效")
		return
	}
	// 仅在验签成功后占用随机数。允许未来时间戳，去重须覆盖完整的双向时间窗口。
	fresh, err := a.deps.Cache.SetNX(ctx, "wxcp:aknonce:"+key+":"+nonce, "1", 2*signatureWindow+time.Second)
	if err != nil {
		fail(c, err)
		return
	}
	if !fresh {
		httpx.ErrorL(c, 401, "请求已使用，请更换随机数并重新签名")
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
	if _, _, err := a.deps.AccessKeys.CheckAccessKey(ctx, key, in.AppID); err != nil {
		fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"access_token": token})
}
