package mcp

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mcpgrant"
)

// Each maintenance tool has its own permission key, equal to its name.
type approvalAction struct {
	name, label, impact string
	required, optional  string
}

var approvalActions = []approvalAction{
	{"refresh_component_token", "强制刷新服务商令牌", "旧令牌将立即失效，影响所有使用服务商令牌的调用。", "", ""},
	{"refresh_authorizer_token", "强制刷新授权方令牌", "该微信账号的旧令牌将立即失效。", "appid", ""},
	{"create_tenant", "代建工作空间", "为指定客户创建工作空间并授予其所有者权限，不占用客户自建额度。", "owner_account_id name", ""},
	{"update_tenant", "修改工作空间名称", "该空间全体成员都将看到新名称。", "tenant_id name", ""},
	{"test_file_storage", "测试文件存储", "用当前生效配置直传一张测试图片，并验证存储回执。", "", ""},
	{"update_public_site", "更新官网信息", "修改的品牌、公众号或备案信息将对外展示。", "", "platform_name wechat_name wechat_guide icp_number icp_url police_number police_url"},
	{"restore_ai_prompt_version", "恢复提示词版本", "将历史正文保存为新版本，影响引用它的后续任务。", "id version expected_version", ""},
	{"test_ai_agent", "付费测试 Agent", "向所选提供商发送一次测试请求。按实际用量计费，由平台承担，不扣工作空间点数。", "id", ""},
	{"replay_callback_event", "重放微信回调", "可能重复执行事件处理、消息发送或下游通知。", "id", ""},
	{"set_tenant_status", "启停工作空间", "停用后该空间的成员将无法继续使用该空间。0 为停用，1 为启用。", "tenant_id status", ""},
	{"change_authorizer_ownership", "迁移或解除微信账号归属", "清除原空间的成员分配、访问密钥授权及下推配置。目标空间为空时解除归属。", "appid tenant_id", ""},
	{"adjust_tenant_credits", "调整工作空间点数", "正数立即发放点数，负数立即扣减可用点数。", "tenant_id points", ""},
	{"reconcile_ai_usage", "核对异常结算", "按原价和核实的用量结算。确认无费用时释放冻结的图片点数。", "tenant_id id release", "usage"},
	{"update_system_setting", "修改系统设置", "更新平台配置，可能改变登录、站点访问、回调或额度。", "key value remark", ""},
}

type Approval struct {
	ID        string          `json:"id"`
	Tool      string          `json:"tool"`
	TokenID   string          `json:"token_id"`
	OwnerID   int64           `json:"owner_id,string"`
	Version   int64           `json:"version"`
	RequestID string          `json:"request_id"`
	ExpiresAt time.Time       `json:"expires_at"`
	Params    json.RawMessage `json:"params"`
	Label     string          `json:"label"`
	Impact    string          `json:"impact"`
	raw       string
}

func approvalTools(mc cache.Cache) []toolDefinition {
	tools := make([]toolDefinition, 0, len(approvalActions))
	for _, action := range approvalActions {
		props := map[string]any{}
		for _, k := range strings.Fields("reason " + action.required + " " + action.optional) {
			switch k {
			case "status", "version", "expected_version":
				props[k] = argType("integer")
			case "release":
				props[k] = argType("boolean")
			case "usage":
				props[k] = map[string]any{"type": "array", "items": map[string]any{"type": "object"}}
			default:
				props[k] = argType("string")
			}
		}
		if action.name == "change_authorizer_ownership" {
			props["tenant_id"] = map[string]any{"type": []string{"string", "null"}}
		}
		required := strings.Fields("reason " + action.required)
		def := defineTool(action.name, "mcp_"+action.name, action.name, props, required, func(ctx context.Context, in arguments, _ writeAudit) (any, error) {
			for k := range in {
				if props[k] == nil {
					return nil, errInvalidArguments
				}
			}
			for _, k := range required {
				if in[k] == nil {
					return nil, errInvalidArguments
				}
			}
			if !action.valid(in) {
				return nil, errInvalidArguments
			}
			id, _ := ctx.Value(identityKey{}).(TokenIdentity)
			if id.Version < 1 || id.OwnerID <= 0 || id.TokenID == "" || !slices.Contains(id.Permissions, action.name) {
				return nil, ErrUnauthenticated
			}
			if mc == nil {
				return nil, errAuditUnavailable
			}
			var nonce [16]byte
			if _, err := rand.Read(nonce[:]); err != nil {
				return nil, err
			}
			params, err := json.Marshal(in)
			if err != nil {
				return nil, err
			}
			reqID, _ := ctx.Value(requestIDKey{}).(string)
			const ttl = 5 * time.Minute
			item := Approval{ID: hex.EncodeToString(nonce[:]), Tool: action.name, TokenID: id.TokenID, OwnerID: id.OwnerID, Version: id.Version,
				RequestID: reqID, ExpiresAt: time.Now().UTC().Add(ttl), Params: params, Label: action.label, Impact: action.impact}
			raw, err := json.Marshal(item)
			if err != nil {
				return nil, err
			}
			ok, err := mc.SetNX(ctx, item.key(), string(raw), ttl)
			if err != nil {
				return nil, err
			}
			if !ok {
				return nil, errAuditUnavailable
			}
			return map[string]any{"status": "confirmation_required", "confirmation_id": item.ID, "expires_at": item.ExpiresAt,
				"admin_path": "/platform/mcp-tokens?confirmation=" + item.ID}, nil
		})
		def.approval = true
		tools = append(tools, def)
	}
	return tools
}

func (a approvalAction) valid(in arguments) bool {
	for key, raw := range in {
		switch key {
		case "tenant_id", "owner_account_id", "id", "points":
			if key == "tenant_id" && a.name == "change_authorizer_ownership" && string(raw) == "null" {
				continue
			}
			text, _, err := field[string](in, key)
			if err != nil {
				return false
			}
			id, err := strconv.ParseInt(text, 10, 64)
			if err != nil || strconv.FormatInt(id, 10) != text || id == 0 || id < 0 && key != "points" && key != "id" {
				return false
			}
		case "status", "version", "expected_version":
			n, _, err := field[int](in, key)
			if err != nil || n < 0 || key == "status" && n > 1 || key == "version" && n == 0 {
				return false
			}
		case "usage":
			var stages []map[string]json.RawMessage
			if json.Unmarshal(raw, &stages) != nil || len(stages) == 0 || len(raw) > 16384 {
				return false
			}
		case "release":
			release, _, err := field[bool](in, key)
			if err != nil || release == (in["usage"] != nil) {
				return false
			}
		default:
			s, _, err := field[string](in, key)
			if err != nil || len(s) > 4096 {
				return false
			}
			switch key {
			case "appid":
				if !appPattern.MatchString(s) {
					return false
				}
			case "key":
				if !slices.Contains(systemSettingKeys, s) {
					return false
				}
			case "reason", "name":
				if strings.TrimSpace(s) == "" || utf8.RuneCountInString(s) > 255 {
					return false
				}
			}
		}
	}
	return a.name != "update_public_site" || len(in) > 1
}

func (p Approval) key() string {
	return "wxcp:mcp:approval:" + strconv.FormatInt(p.OwnerID, 10) + ":" + p.ID
}

// ReadApproval always verifies the current database grant. A request is never
// transferable to another administrator, including another owner.
func ReadApproval(ctx context.Context, db *sql.DB, mc cache.Cache, owner int64, id string) (Approval, error) {
	p := Approval{ID: id, OwnerID: owner}
	if _, err := hex.DecodeString(id); len(id) != 32 || err != nil || owner <= 0 {
		return Approval{}, ErrTokenChanged
	}
	raw, ok, err := mc.Get(ctx, p.key())
	if err != nil {
		return Approval{}, err
	}
	if !ok || json.Unmarshal([]byte(raw), &p) != nil || p.OwnerID != owner || p.ID != id || !p.ExpiresAt.After(time.Now()) {
		return Approval{}, ErrTokenChanged
	}
	if !slices.ContainsFunc(approvalActions, func(a approvalAction) bool { return a.name == p.Tool }) {
		return Approval{}, ErrTokenChanged
	}
	var ver int64
	err = db.QueryRowContext(ctx, `SELECT t.ver FROM mcp_tokens t JOIN admin_user a ON a.id=t.created_by
 JOIN mcp_function_grant g ON g.token_kind=? AND g.token_id=t.id AND BINARY g.permission_key=?
 WHERE t.id=? AND t.created_by=? AND t.revoked_at IS NULL AND (t.expires_at IS NULL OR t.expires_at>?)
 AND a.status=1 AND a.role IN ('owner','admin')`, mcpgrant.Platform, p.Tool, p.TokenID, owner, time.Now().UTC()).Scan(&ver)
	if errors.Is(err, sql.ErrNoRows) {
		return Approval{}, ErrTokenChanged
	}
	if err != nil {
		return Approval{}, err
	}
	if ver != p.Version {
		return Approval{}, ErrTokenChanged
	}
	p.raw = raw
	return p, nil
}

func (p Approval) Consume(ctx context.Context, mc cache.Cache) error {
	ok, err := mc.CompareAndSwap(ctx, p.key(), p.raw, "")
	if err != nil {
		return err
	}
	if !ok {
		return ErrTokenChanged
	}
	return nil
}
