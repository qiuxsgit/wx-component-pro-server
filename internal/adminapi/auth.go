package adminapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
)

// badCredentialsMsg 是登录失败的唯一对外文案。
//
// [重要] 「用户不存在」与「密码错误」必须共用它。区分开等于免费送一个
// 用户名枚举接口 —— 攻击者靠响应差异就能确认哪个用户名是真的。
//
// [已知取舍，不是疏漏] 文案统一挡不住**时序**差异：用户不存在时直接返回，
// 而密码错误要跑 bcrypt cost 12（约 200-300ms），两条路径差两个数量级，
// 拿秒表就能区分。标准修法是对不存在的用户也跑一次针对固定假哈希的 bcrypt
// 把耗时拉平，但那会让这个**未鉴权**端点变成 250ms/请求的 CPU 消耗点。
// 权衡后接受该侧信道，改为用下面的失败限速压制枚举速度：只有一个管理员账号、
// 管理端在 Nginx 同域内网、且 /setup/status 本就公开暴露初始化状态，
// 枚举出「admin 存在」的收益极低。若将来管理端对公网开放或引入多账号，
// 这个决定必须重新评估。
const badCredentialsMsg = "用户名或密码错误"

// 登录失败限速：同一 (用户名, 来源 IP) 5 分钟内最多 10 次失败。
// 来自设计文档 §5.3。它同时是上面那条时序取舍成立的前提 —— 没有它，
// 侧信道可以被高频利用。
const (
	loginFailWindow = 5 * time.Minute
	loginFailMax    = 10
)

// loginFailKey 构造失败计数器的缓存键。
func loginFailKey(username, ip string) string {
	return "wxcp:loginfail:" + username + ":" + ip
}

// overLoginFailLimit 判断该 (用户名, IP) 是否已被限速。
//
// [重要] 缓存故障时**放行**而非拒绝：宁可短暂失去限速，也不能因为 Redis 抖动
// 就把管理员锁在自己的后台外面。这与回调管线「Redis 幂等写失败则降级由 DB 唯一键兜底」
// 是同一条取舍原则。
func (a *API) overLoginFailLimit(ctx context.Context, username, ip string) bool {
	v, ok, err := a.d.MC.Get(ctx, loginFailKey(username, ip))
	if err != nil {
		a.d.Logger.Warn("adminapi: 读登录失败计数出错，本次放行", "err", err)
		return false
	}
	if !ok {
		return false
	}
	n, convErr := strconv.Atoi(v)
	return convErr == nil && n >= loginFailMax
}

// noteLoginFailure 记一次失败。首次失败时给计数器装上窗口过期时间。
func (a *API) noteLoginFailure(ctx context.Context, username, ip string) {
	key := loginFailKey(username, ip)
	n, err := a.d.MC.Incr(ctx, key)
	if err != nil {
		a.d.Logger.Warn("adminapi: 记登录失败计数出错", "err", err)
		return
	}
	if n == 1 {
		// Incr 不带 TTL，首次计数后补上窗口，否则计数器永不过期。
		if err := a.d.MC.Set(ctx, key, "1", loginFailWindow); err != nil {
			a.d.Logger.Warn("adminapi: 设登录失败计数窗口出错", "err", err)
		}
	}
}

func (a *API) login(c *gin.Context) {
	ctx := c.Request.Context()

	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.Username == "" || req.Password == "" {
		httpx.ErrorL(c, http.StatusBadRequest, "缺少用户名或密码")
		return
	}

	ip := c.ClientIP()
	if a.overLoginFailLimit(ctx, req.Username, ip) {
		// 注意这条响应刻意与 401 不同：它不泄露账号是否存在（限速是按
		// 「你这个 IP 对这个用户名试太多次」触发的，与账号真伪无关）。
		httpx.ErrorL(c, http.StatusTooManyRequests, "尝试过于频繁，请稍后再试")
		return
	}

	user, err := a.d.Users.GetByUsername(ctx, req.Username)
	switch {
	case err == nil:
	case errors.Is(err, adminuser.ErrNotFound):
		// 不打用户名：登录失败的入参本身就是攻击者可控的，记它只会把日志喂脏。
		a.d.Logger.Warn("adminapi: 登录失败")
		a.noteLoginFailure(ctx, req.Username, ip)
		httpx.ErrorL(c, http.StatusUnauthorized, badCredentialsMsg)
		return
	default:
		httpx.Fail(c, http.StatusInternalServerError, "登录失败", err)
		return
	}

	if err := adminuser.VerifyPassword(user.PasswordHash, req.Password); err != nil {
		a.d.Logger.Warn("adminapi: 登录失败")
		a.noteLoginFailure(ctx, req.Username, ip)
		httpx.ErrorL(c, http.StatusUnauthorized, badCredentialsMsg)
		return
	}

	id, err := a.d.AdminSession.Create(ctx, user.Username)
	if err != nil {
		httpx.Fail(c, http.StatusInternalServerError, "创建会话失败", err)
		return
	}
	a.d.AdminSession.SetCookie(c, adminsession.CookieAdmin, id)

	if err := a.d.MC.Del(ctx, loginFailKey(req.Username, ip)); err != nil {
		a.d.Logger.Warn("adminapi: 清登录失败计数出错", "err", err)
	}

	// 记录登录足迹失败不该阻断登录本身。
	if err := a.d.Users.TouchLogin(ctx, user.ID, ip); err != nil {
		a.d.Logger.Error("adminapi: 记录登录足迹失败", "err", err)
	}
	a.d.Logger.Info("adminapi: 登录成功", "username", user.Username, "ip", ip)

	httpx.OK(c, gin.H{"username": user.Username})
}

func (a *API) logout(c *gin.Context) {
	if sid, err := c.Cookie(adminsession.CookieAdmin); err == nil {
		if err := a.d.AdminSession.Destroy(c.Request.Context(), sid); err != nil {
			a.d.Logger.Error("adminapi: 销毁会话失败", "err", err)
		}
	}
	a.d.AdminSession.ClearCookie(c, adminsession.CookieAdmin)
	httpx.NoData(c)
}

func (a *API) me(c *gin.Context) {
	httpx.OK(c, gin.H{"username": adminsession.Subject(c)})
}
