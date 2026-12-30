package mcp

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"regexp"
	"strconv"
)

// 流水保存的是验签解密后的 Message，Raw 由 encoding/json 自动解开 Base64。
// 只解码该条流水，不接受外部密文，也不进入重放管线。
func (d diagnostics) decryptCallbackEvent(ctx context.Context, q filters) (any, error) {
	if q.id <= 0 {
		return nil, errInvalidArguments
	}
	v, err := d.one(ctx, callbackColumns+",process_error,payload FROM callback_event WHERE id=?", q.id)
	if err != nil {
		return nil, err
	}
	row := v.(map[string]any)
	appID, _ := row["authorizer_appid"].(string)
	row["authorizer_appid"] = callbackIDTail(appID)
	reason, _ := row["process_error"].(string)
	row["process_error"] = callbackDiagnostic(reason)
	body, _ := row["payload"].(string)
	delete(row, "payload")
	var event struct{ Raw []byte }
	if json.Unmarshal([]byte(body), &event) != nil || len(event.Raw) == 0 {
		row["decode_status"] = "unavailable"
		return row, nil
	}
	decoded, ok := decodeCallback(event.Raw)
	if !ok {
		row["decode_status"] = "invalid"
		return row, nil
	}
	row["decode_status"] = "ok"
	row["decoded"] = decoded
	return row, nil
}

var callbackCode = regexp.MustCompile(`(?i)(?:errcode[=: ]+|微信错误码 |HTTP )-?[0-9]{1,8}\b`)
var filingError = regexp.MustCompile(`^暂时无法核实微信状态，请刷新后再试(（(获取授权方令牌失败|认证查单(微信错误码 -?[0-9]{1,8}|字段类型异常 [a-z_]{1,32}|缺少状态|请求超时|请求或响应异常|账号或任务不匹配))）)?$`)

func callbackDiagnostic(reason string) string {
	if reason == "" || filingError.MatchString(reason) {
		return reason
	}
	if code := callbackCode.FindString(reason); code != "" {
		return code + "（其余内容已脱敏）"
	}
	return "处理详情已脱敏"
}

var eventName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)

func callbackIDTail(value string) string {
	if len(value) <= 8 || !appPattern.MatchString(value) {
		return ""
	}
	return "****" + value[len(value)-4:]
}

// 仅投影事件标识和状态值，未知字段、用户消息、链接、凭据和个人资料均不返回。
func decodeCallback(raw []byte) (map[string]any, bool) {
	fields := map[string]any{}
	if json.Valid(raw) {
		if json.Unmarshal(raw, &fields) != nil || fields == nil {
			return nil, false
		}
	} else {
		var doc struct {
			XMLName xml.Name `xml:"xml"`
			Fields  []struct {
				XMLName xml.Name
				Value   string `xml:",chardata"`
			} `xml:",any"`
		}
		if xml.Unmarshal(raw, &doc) != nil {
			return nil, false
		}
		for _, f := range doc.Fields {
			fields[f.XMLName.Local] = f.Value
		}
	}
	out := map[string]any{}
	for k, v := range fields {
		s, _ := v.(string)
		switch k {
		case "InfoType", "MsgType", "Event", "Status":
			if eventName.MatchString(s) {
				out[k] = s
			}
		case "message":
			if s == "支付完成" {
				out[k] = s
			}
		case "task_status", "apply_status", "procedure_status", "beian_status", "status", "errcode", "result", "verify_status", "face_status", "expired", "CreateTime", "SuccTime", "FailTime", "DelayTime":
			if n, ok := v.(float64); ok {
				s = strconv.FormatFloat(n, 'f', -1, 64)
			}
			if n, err := strconv.ParseInt(s, 10, 32); err == nil {
				out[k] = n
			}
		case "appid", "AppId", "authorizer_appid", "AuthorizerAppid", "verify_appid", "taskid", "task_id", "procedure_id":
			if masked := callbackIDTail(s); masked != "" {
				out[k] = masked
			}
		}
	}
	return out, true
}
