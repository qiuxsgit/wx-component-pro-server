package oaclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
)

// MessageRequest 只向 OA 的固定业务入口提交，身份和归属由服务商填入。
type MessageRequest struct {
	TenantID        int64           `json:"tenant_id,string"`
	AppID           string          `json:"appid"`
	Binding         string          `json:"binding"`
	Source          string          `json:"source"`
	ActorID         int64           `json:"actor_id,string"`
	Kind            string          `json:"kind"`
	Action          string          `json:"action"`
	TargetOwnership string          `json:"target_ownership,omitempty"`
	Payload         json.RawMessage `json:"payload"`
}

type MessageResult struct {
	Data       json.RawMessage
	TemplateID string
	ErrCode    int
}

type messageError struct {
	code int
	hint string
}

func (e messageError) Error() string { return e.hint }

func MessageFailure(err error) (int, string) {
	if e, ok := err.(messageError); ok {
		return e.code, e.hint
	}
	return 50200, "通知服务暂不可用，请稍后重试"
}

// 只转发白名单子码与本地提示，微信错误原文和上游异常不进入日志。
func oaFailure(code, wx int) error {
	switch code {
	case 40000:
		return messageError{code, "请检查通知参数、模板和跳转配置"}
	case 40101:
		return messageError{code, "请重新登录"}
	case httpx.SubForbidden:
		return messageError{code, "请核对认证服务号、微信权限集、账号归属和操作权限"}
	case httpx.SubMessageResultUnknown:
		return messageError{code, "微信处理结果未知，请先核实，避免重复提交"}
	case httpx.SubWechatAPIError:
		hint := "请核对通知开通状态、模板、参数和小程序关联"
		switch wx {
		case 43101:
			hint = "用户未订阅或订阅次数已用尽"
		case 45009, 45011:
			hint = "微信接口已限频，请稍后再试"
		case 40003, 43004:
			hint = "请核对收件人是否属于并关注当前服务号"
		case 40037:
			hint = "请核对当前账号的模板 ID"
		case 47003:
			hint = "请核对模板字段和内容格式"
		}
		if wx != 0 {
			hint = fmt.Sprintf("微信拒绝请求（%d），%s", wx, hint)
		}
		return messageError{code, hint}
	}
	return messageError{50200, "通知服务暂不可用，请稍后重试"}
}

func (c *Client) Messages(ctx context.Context, in MessageRequest) (MessageResult, error) {
	var out MessageResult
	if c == nil {
		return out, oaFailure(50200, 0)
	}
	body, err := json.Marshal(in)
	if err != nil || len(body) > 2<<20 {
		return out, oaFailure(40000, 0)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/internal/oa/messages", bytes.NewReader(body))
	if err != nil || c.signer.Sign(req, body) != nil {
		return out, oaFailure(50200, 0)
	}
	req.Header.Set("Content-Type", "application/json")
	failure := 50200
	if in.Action == "send" || in.Action == "add" || in.Action == "delete" {
		failure = httpx.SubMessageResultUnknown
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return out, oaFailure(failure, 0)
	}
	defer resp.Body.Close() //nolint:errcheck // response
	if resp.StatusCode == http.StatusUnauthorized {
		return out, oaFailure(50200, 0)
	}
	if resp.StatusCode != http.StatusOK {
		return out, oaFailure(failure, 0)
	}
	var env struct {
		Code, SubCode int
		Data          json.RawMessage
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (8<<20)+1))
	if err != nil || len(raw) > 8<<20 || json.Unmarshal(raw, &env) != nil {
		return out, oaFailure(failure, 0)
	}
	if env.Code != 200 || env.SubCode != 0 {
		if env.Code != env.SubCode/100 {
			return out, oaFailure(failure, 0)
		}
		switch env.SubCode {
		case httpx.SubWechatAPIError:
			out.ErrCode, _ = strconv.Atoi(resp.Header.Get("X-Wechat-Errcode"))
		case 40000, 40101, httpx.SubForbidden, 50200, httpx.SubMessageResultUnknown:
		default:
			return out, oaFailure(failure, 0)
		}
		return out, oaFailure(env.SubCode, out.ErrCode)
	}
	if len(env.Data) == 0 || env.Data[0] != '{' {
		return out, oaFailure(failure, 0)
	}
	switch in.Action {
	case "send":
		var receipt struct {
			Accepted bool   `json:"accepted"`
			MsgID    string `json:"msgid,omitempty"`
		}
		if json.Unmarshal(env.Data, &receipt) != nil || !receipt.Accepted {
			return out, oaFailure(failure, 0)
		}
		out.Data, _ = json.Marshal(receipt)
	case "add":
		var added struct {
			ID string `json:"template_id"`
		}
		if json.Unmarshal(env.Data, &added) != nil || added.ID == "" {
			return out, oaFailure(failure, 0)
		}
		out.TemplateID = added.ID
		out.Data, _ = json.Marshal(added)
	case "delete":
		out.Data = json.RawMessage(`{}`)
	default:
		out.Data = env.Data
	}
	return out, nil
}
