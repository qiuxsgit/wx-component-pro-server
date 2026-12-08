package userapi

import (
	_ "embed"
	"encoding/base64"
	"html/template"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/render"
)

//go:embed scanresult.html
var scanResultHTML string

// Same default icon as the console's src/assets/brand.png.
//
//go:embed scanresult-brand.png
var scanResultBrand []byte

var scanResultTemplate = template.Must(template.New("scan-result").Parse(scanResultHTML))
var scanResultIcon = template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(scanResultBrand))

type scanResultPage struct {
	Status      string
	Title       string
	Summary     string
	Next        string
	Instruction string
	Icon        template.URL
}

var scanResultPages = map[string]scanResultPage{
	"succeeded": {
		Title:       "授权成功",
		Summary:     "微信账号已加入发起授权的工作空间。",
		Next:        "回到电脑继续",
		Instruction: "点击弹窗中的「查看账号」。",
	},
	"pending": {
		Title:       "授权处理中",
		Summary:     "工作台正在确认授权结果。",
		Next:        "回到电脑查看结果",
		Instruction: "微信扫码授权弹窗会自动更新。",
	},
	"failed": {
		Title:       "授权未完成",
		Summary:     "工作台未能完成本次授权。",
		Next:        "回到电脑查看详情",
		Instruction: "请查看原扫码弹窗，按电脑端提示继续。",
	},
	"expired": {
		Title:       "二维码已过期",
		Summary:     "本次扫码授权已失效。",
		Next:        "回到电脑重新获取",
		Instruction: "点击「重新获取二维码」，再用微信扫码。",
	},
}

func renderScanResult(c *gin.Context, status string) {
	page, ok := scanResultPages[status]
	if !ok {
		status = "expired"
		page = scanResultPages[status]
	}
	page.Status = status
	page.Icon = scanResultIcon
	c.Render(http.StatusOK, render.HTML{Template: scanResultTemplate, Data: page})
}
