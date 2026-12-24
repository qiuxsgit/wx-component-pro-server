package adminapi

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/aicredit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/filestorage"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mcp"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
)

type approvedParams struct {
	ID       int64         `json:"id,string"`
	TenantID *int64        `json:"tenant_id,string"`
	OwnerID  int64         `json:"owner_account_id,string"`
	Name     string        `json:"name"`
	AppID    string        `json:"appid"`
	Status   tenant.Status `json:"status"`
	Points   int64         `json:"points,string"`
	Version  int           `json:"version"`
	Expected int           `json:"expected_version"`
	Key      string        `json:"key"`
	Value    string        `json:"value"`
	Remark   string        `json:"remark"`
	platformsetting.SiteUpdate
	creditReconciliation
}

type confirmationInput struct {
	Revision string               `json:"revision"`
	Text     string               `json:"text"`
	File     *filestorage.Request `json:"file"`
}

func (a *API) mcpApproval(c *gin.Context) {
	ctx := c.Request.Context()
	actor := adminsession.UserID(c)
	item, err := mcp.ReadApproval(ctx, a.d.DashboardDB, a.d.MC, actor, c.Param("confirmation"))
	if err != nil {
		approvalError(c, err)
		return
	}
	var in approvedParams
	decoder := json.NewDecoder(bytes.NewReader(item.Params))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&in) != nil {
		approvalError(c, mcp.ErrTokenInput)
		return
	}
	if c.Request.Method == http.MethodPost {
		defer oplog.SetDetail(c, map[string]any{"mcp_tool": item.Tool, "token_id": item.TokenID, "mcp_request_id": item.RequestID, "target_id": strconv.FormatInt(in.ID, 10), "reason": in.Reason})
		oplog.SetTarget(c, oplog.Target{TenantID: in.TenantID, AppID: in.AppID})
	}
	snapshot, probe, err := item.Snapshot(ctx, a.d.DashboardDB, a.d.AIAgents)
	if err != nil {
		approvalError(c, err)
		return
	}
	var probeVersion string
	if probe != nil {
		probeVersion = probe.Revision + ":" + strconv.FormatInt(probe.PriceID, 10)
	}
	raw, err := json.Marshal([]any{item, snapshot, probeVersion})
	if err != nil {
		approvalError(c, err)
		return
	}
	sum := sha256.Sum256(raw)
	revision := hex.EncodeToString(sum[:])
	if c.Request.Method == http.MethodGet {
		httpx.OK(c, gin.H{"approval": item, "current": snapshot, "revision": revision})
		return
	}
	var input confirmationInput
	if c.ShouldBindJSON(&input) != nil || input.Revision != revision {
		httpx.ErrorL(c, http.StatusConflict, "目标或费用已变化，请重新查看并确认")
		return
	}
	if probe != nil && (strings.TrimSpace(input.Text) == "" || utf8.RuneCountInString(input.Text) > 512) {
		httpx.ErrorL(c, http.StatusBadRequest, "请填写 1–512 个字符的测试文本")
		return
	}
	if item.Tool == "test_file_storage" && input.File == nil {
		httpx.ErrorL(c, http.StatusBadRequest, "请选择测试图片")
		return
	}
	if err := item.Consume(ctx, a.d.MC); err != nil {
		approvalError(c, err)
		return
	}
	switch item.Tool {
	case "refresh_component_token":
		a.refreshComponentToken(c)
		return
	case "refresh_authorizer_token":
		c.Params = append(c.Params, gin.Param{Key: "appid", Value: in.AppID})
		a.refreshAuthorizerToken(c)
		return
	case "create_tenant":
		created, err := a.d.Tenants.Create(ctx, tenant.CreateParams{Name: in.Name, OwnerAccountID: in.OwnerID})
		if err != nil {
			tenantOperationError(c, err)
			return
		}
		oplog.SetTarget(c, oplog.Target{TenantID: &created.ID})
		httpx.OK(c, gin.H{"tenant_id": strconv.FormatInt(created.ID, 10)})
		return
	case "update_tenant":
		err = a.d.Tenants.UpdateName(ctx, *in.TenantID, in.Name)
	case "test_file_storage":
		cfg, loadErr := a.d.Settings.Files.Config(ctx)
		if loadErr != nil {
			storageError(c, loadErr)
			return
		}
		a.runStorageTest(c, cfg, input.File, nil)
		return
	case "update_public_site":
		err = a.d.Settings.UpdateSite(ctx, in.SiteUpdate)
	case "restore_ai_prompt_version":
		row := snapshot.(map[string]any)
		_, err = a.d.AIAgents.UpsertAssetAudited(ctx, row["kind"].(string), oaedit.AssetPatch{
			Name: row["name"].(string), NamePresent: true, Content: row["requested_content"].(string), ContentPresent: true,
		}, &in.Expected, func(_ *sql.Tx, updatedID int64) error {
			if updatedID != in.ID {
				return oaedit.ErrPromptConflict
			}
			return nil
		})
	case "test_ai_agent":
		n, usage, err := probe.Run(ctx, input.Text)
		if err != nil {
			httpx.ErrorL(c, http.StatusBadGateway, "测试未取得有效回复，请核实提供商用量后再决定是否重试")
			return
		}
		httpx.OK(c, gin.H{"output_characters": n, "usage": usage})
		return
	case "replay_callback_event":
		c.Params = append(c.Params, gin.Param{Key: "id", Value: strconv.FormatInt(in.ID, 10)})
		a.replayCallbackEvent(c)
		return
	case "set_tenant_status":
		err = a.d.Tenants.SetStatus(ctx, *in.TenantID, in.Status)
	case "change_authorizer_ownership":
		change, err := a.d.Profiles.MoveOwnership(ctx, in.AppID, in.TenantID)
		if err != nil {
			ownershipError(c, err)
			return
		}
		auditOwnership(c, in.AppID, change)
	case "adjust_tenant_credits":
		_, err = a.d.OfficialAICredits.Adjust(ctx, aicredit.Adjustment{WorkspaceID: *in.TenantID, ActorID: actor, RequestKey: "mcp:" + item.ID, Points: in.Points, Reason: in.Reason})
		if err != nil {
			officialAICreditError(c, err)
			return
		}
	case "reconcile_ai_usage":
		usage, err := in.stages()
		if err == nil {
			err = a.d.OfficialAICredits.Reconcile(ctx, *in.TenantID, in.ID, actor, in.Reason, usage)
		}
		if err != nil {
			officialAICreditError(c, err)
			return
		}
	case "update_system_setting":
		_, err = a.d.Settings.UpdateSetting(ctx, in.Key, &in.Value, in.Remark)
	default:
		err = mcp.ErrTokenInput
	}
	if err != nil {
		approvalError(c, err)
		return
	}
	httpx.NoData(c)
}

func approvalError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, mcp.ErrTokenChanged), errors.Is(err, sql.ErrNoRows), errors.Is(err, oaedit.ErrPromptConflict), errors.Is(err, tenant.ErrNotFound):
		httpx.ErrorL(c, http.StatusConflict, "请求已失效、已使用或目标已变更，请重新发起")
	case errors.Is(err, mcp.ErrTokenInput):
		httpx.ErrorL(c, http.StatusBadRequest, "请核对操作参数")
	case errors.Is(err, tenant.ErrInvalidName), errors.Is(err, platformsetting.ErrInvalid), errors.Is(err, oaedit.ErrPriceUnavailable), errors.Is(err, oaedit.ErrModelNotFound):
		httpx.ErrorL(c, http.StatusBadRequest, err.Error())
	default:
		aiAdminError(c, err)
	}
}
