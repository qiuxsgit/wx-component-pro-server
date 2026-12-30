package mpregistration

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

const (
	Official   = "official"
	Enterprise = "enterprise"
	Personal   = "personal"
)

var (
	ErrInvalid    = errors.New("注册信息有误")
	ErrConflict   = errors.New("注册申请状态已变化")
	ErrNotReady   = errors.New("暂时无法核实注册结果")
	wxUserPattern = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{5,19}$`)
	codes         = []*regexp.Regexp{nil, regexp.MustCompile(`^[A-Z0-9]{18}$`), regexp.MustCompile(`^[A-Z0-9]{8}-?[A-Z0-9]$`), regexp.MustCompile(`^[0-9]{15}$`)}
)

type Filter struct {
	Keyword, Kind, Status string
	Limit, Offset         int
}
type DirectInput struct {
	Kind               string `json:"kind"`
	WXUser             string `json:"wxuser,omitempty"`
	Name               string `json:"name,omitempty"`
	Code               string `json:"code,omitempty"`
	CodeType           int    `json:"code_type,omitempty"`
	LegalPersonaName   string `json:"legal_persona_name,omitempty"`
	LegalPersonaWechat string `json:"legal_persona_wechat,omitempty"`
}
type Resolution struct {
	Created  *bool  `json:"created"`
	AppID    string `json:"appid"`
	Evidence string `json:"evidence"`
}

type DirectWeChat interface {
	RegisterMiniProgram(context.Context, string, wxopen.RegistrationRequest) (wxopen.RegistrationResponse, error)
}

func (d *DirectInput) normalize() error {
	switch d.Kind {
	case Personal:
		*d = DirectInput{Kind: Personal, WXUser: strings.TrimSpace(d.WXUser)}
		if !wxUserPattern.MatchString(d.WXUser) {
			return fmt.Errorf("%w：请输入本人微信号，不能使用昵称或手机号", ErrInvalid)
		}
	case Enterprise:
		d.WXUser = ""
		d.Name = strings.TrimSpace(d.Name)
		d.LegalPersonaName = strings.TrimSpace(d.LegalPersonaName)
		d.LegalPersonaWechat = strings.TrimSpace(d.LegalPersonaWechat)
		d.Code = strings.ToUpper(strings.TrimSpace(d.Code))
		if d.Name == "" || len([]rune(d.Name)) > 128 || d.LegalPersonaName == "" || len([]rune(d.LegalPersonaName)) > 64 || !wxUserPattern.MatchString(d.LegalPersonaWechat) {
			return fmt.Errorf("%w：请核对主体名称、法人姓名与微信号", ErrInvalid)
		}
		if d.CodeType < 1 || d.CodeType > 3 || !codes[d.CodeType].MatchString(d.Code) {
			return fmt.Errorf("%w：企业代码与所选类型不匹配", ErrInvalid)
		}
		if d.CodeType == 2 && len(d.Code) == 9 {
			d.Code = d.Code[:8] + "-" + d.Code[8:]
		}
	default:
		return ErrInvalid
	}
	return nil
}
func (d DirectInput) key() [32]byte {
	if d.Kind == Personal {
		return sha256.Sum256([]byte("personal:" + strings.ToLower(d.WXUser)))
	}
	return sha256.Sum256([]byte(fmt.Sprintf("enterprise:%d:%s", d.CodeType, d.Code)))
}
func (d DirectInput) subject() string {
	if d.Kind == Enterprise {
		return strings.ReplaceAll(d.Name, d.LegalPersonaName, "＊＊")
	}
	return d.WXUser[:2] + "••••" + d.WXUser[len(d.WXUser)-2:]
}
func personalProgress(status int) (Status, string) {
	switch status {
	case 0, 3, 4, 6, 7, 9, 10, 13:
		return Awaiting, "请本人在微信中完成身份核验"
	case 1:
		return Expired, "本次微信核验已过期"
	case 2:
		return Failed, "本人已拒绝注册申请"
	case 5, 8, 11, 14:
		return Failed, "微信核验或创建失败，请核对微信号与本人身份"
	case 12:
		return Processing, "微信已创建小程序，等待注册结果通知"
	default:
		return noticeProgress(status)
	}
}
func noticeProgress(status int) (Status, string) {
	switch status {
	case 0:
		return Partial, ""
	case 100001, 100002, 100003:
		return Expired, "法人未在规定时间内完成核验"
	case 101, 102:
		return Failed, "请核对企业登记状态及名称"
	case -1, 103, 104, 105:
		return Failed, "注册未通过，请核对主体及实名信息"
	case 1001, 1003, 1005, 1007:
		return Failed, "微信账号或主体已达到注册数量上限"
	case 1002, 1004, 1006, 1008:
		return Failed, "微信限制了当前主体或管理员注册"
	default:
		return Unknown, "微信返回的注册结果待核实"
	}
}
