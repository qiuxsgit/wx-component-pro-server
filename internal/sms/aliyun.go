package sms

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"

	openapi "github.com/alibabacloud-go/darabonba-openapi/v2/client"
	dysmsapi "github.com/alibabacloud-go/dysmsapi-20170525/v4/client"
	util "github.com/alibabacloud-go/tea-utils/v2/service"
	"github.com/alibabacloud-go/tea/tea"
)

// Tea 在进程启动时确定是否记录完整请求，其中含验证码和授权头。
var teaSDKDebug = slices.Contains(strings.Split(os.Getenv("DEBUG"), ","), "tea")

type aliyunSender struct {
	client       *dysmsapi.Client
	signName     string
	templateCode string
}

// NewAliyun 创建使用已审核签名和模板的阿里云短信发送器。
func NewAliyun(accessKeyID, accessKeySecret, signName, templateCode string) (Sender, error) {
	if accessKeyID == "" || accessKeySecret == "" || signName == "" || templateCode == "" {
		return nil, ErrUnavailable
	}
	if teaSDKDebug {
		return nil, errors.New("sms: disable Tea SDK request logging before configuring the sender")
	}
	client, err := dysmsapi.NewClient(&openapi.Config{
		AccessKeyId:     tea.String(accessKeyID),
		AccessKeySecret: tea.String(accessKeySecret),
		Endpoint:        tea.String("dysmsapi.aliyuncs.com"),
		Protocol:        tea.String("https"),
		ConnectTimeout:  tea.Int(1000),
		ReadTimeout:     tea.Int(3000),
	})
	if err != nil {
		return nil, errors.New("sms: could not initialize Aliyun sender")
	}
	return &aliyunSender{client: client, signName: signName, templateCode: templateCode}, nil
}

func (s *aliyunSender) Send(ctx context.Context, phone, code string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	params, err := json.Marshal(struct {
		Code string `json:"code"`
	}{Code: code})
	if err != nil {
		return errSendFailed
	}
	// SDK v4 不接收 context，连接和总请求时长由客户端超时限制。
	response, err := s.client.SendSmsWithOptions(&dysmsapi.SendSmsRequest{
		PhoneNumbers:  tea.String(phone),
		SignName:      tea.String(s.signName),
		TemplateCode:  tea.String(s.templateCode),
		TemplateParam: tea.String(string(params)),
	}, &util.RuntimeOptions{Autoretry: tea.Bool(false)})
	if err != nil || response == nil || response.Body == nil || tea.StringValue(response.Body.Code) == "" {
		return errDeliveryUnknown
	}
	if tea.StringValue(response.Body.Code) != "OK" {
		return errSendFailed
	}
	return nil
}
