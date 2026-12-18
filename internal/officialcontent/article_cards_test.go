package officialcontent

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

const mpTarget = ` data-miniprogram-appid="wx0189abcd0189abcd" data-miniprogram-path="pages/a?a=2&amp;b=1"`
const profileCard = `<mp-common-profile data-pluginname="mpprofile" data-id="MzEyMw==" data-nickname="工作室"></mp-common-profile>`
const miniCard = `<mp-miniprogram` + mpTarget + ` data-miniprogram-title="试试" data-miniprogram-imageurl="https://mmbiz.qpic.cn/abc"></mp-miniprogram>`
const textCard = `<a` + mpTarget + ` href="">记账</a>`
const imageCard = `<a` + mpTarget + ` href=""><img src="https://mmbiz.qpic.cn/a"></a>`
const compactLink = `<a` + mpTarget + ` href=""><img src="https://wx.qlogo.cn/mmopen/avatar"><strong>下单前</strong><span>聊天记账</span></a>`
const compactReadback = `<a` + mpTarget + ` class="weapp" data-miniprogram-nickname="下单前" data-miniprogram-title="下单前" style="display:block;"><img data-src="https://wx.qlogo.cn/mmopen/avatar?wx_lazy=1" data-type="png"><b><span>下单前</span></b><span style="color:#777;">聊天记账</span></a>`

func TestCompactWechatReadback(t *testing.T) {
	sent := platformWechatArticle(PlatformArticle{Content: compactLink})
	if err := prepareWechatCards(sent); err != nil {
		t.Fatal(err)
	}
	before := articleText(sent, "content")
	if kind := changedCard(before, compactReadback); kind != "" {
		t.Errorf("formatting alone triggered %s", kind)
	}
	for _, body := range []string{"", strings.Replace(compactReadback, "wx0189", "wx0190", 1),
		strings.Replace(compactReadback, "a=2", "a=3", 1), strings.Replace(compactReadback, ">下单前", ">其它", 1),
		strings.Replace(compactReadback, "聊天记账", "其它", 1), strings.Replace(compactReadback, "/avatar", "/other", 1)} {
		if changedCard(before, body) != "小程序小卡片" {
			t.Errorf("missed changed card: %s", body)
		}
	}
}

func TestCardRoundTrip(t *testing.T) {
	for _, body := range []string{profileCard, miniCard, textCard, imageCard} {
		clean := sanitizePlatformContent(body)
		if canonicalWechatBody(clean) != canonicalWechatBody(body) {
			t.Errorf("lost %s => %s", body, clean)
		}
	}
	local := `<mp-miniprogram` + mpTarget + ` data-miniprogram-title="试试" data-oa-name="记账" data-draft-asset="123" onclick="bad"></mp-miniprogram>`
	clean := sanitizePlatformContent(local)
	if !slices.Equal(platformContentAssetIDs(clean), []int64{123}) || !strings.Contains(clean, "data-oa-name") || strings.Contains(clean, "onclick") {
		t.Fatal(clean)
	}
}

func TestCardChecks(t *testing.T) {
	cardMismatch := func(a, b string) bool { return changedCard(a, b) != "" }
	for _, body := range []string{strings.Replace(miniCard, "pages/a", "javascript:bad", 1), strings.Replace(profileCard, "MzEyMw==", "gh_123", 1), strings.Replace(miniCard, "mmbiz.qpic.cn", "example.com", 1), strings.Replace(imageCard, "<img", "<script></script><img", 1)} {
		if validateCards(body, false) == nil {
			t.Errorf("accepted %s", body)
		}
	}
	for _, body := range []string{miniCard, profileCard, textCard, imageCard} {
		if err := validateCards(body, false); err != nil {
			t.Error(err)
		}
		if !cardMismatch(body, "") || cardMismatch(body, body) {
			t.Errorf("bad comparison %s", body)
		}
	}
	if !cardMismatch(textCard, strings.Replace(textCard, "a=2", "a=4", 1)) || !cardMismatch(profileCard+textCard, textCard+profileCard) {
		t.Fatal("changed target or order")
	}
	if !cardMismatch(textCard, strings.Replace(textCard, "记账", "换", 1)) {
		t.Fatal("changed label")
	}
	if cardMismatch(imageCard, strings.Replace(imageCard, "/a\"", "/a?wx_lazy=1\"", 1)) {
		t.Fatal("temporary query")
	}
}

func TestCardWechatWriteAndWarning(t *testing.T) {
	link := strings.Replace(textCard, `href=""`, `href="https://mp.weixin.qq.com/s/x" data-oa-avatar="https://wx.qlogo.cn/mmopen/avatar"`, 1)
	if got := sanitizePlatformContent(link); !strings.Contains(got, "/s/x") || !strings.Contains(got, "data-oa-avatar") {
		t.Fatal(got)
	}
	copy := platformWechatArticle(PlatformArticle{Content: link})
	if err := prepareWechatCards(copy); err != nil || strings.Contains(articleText(copy, "content"), "data-oa-avatar") {
		t.Fatal("local avatar sent")
	}
	body := strings.Replace(miniCard, mpTarget, mpTarget+` data-oa-name="我的小程序"`, 1)
	article := platformWechatArticle(PlatformArticle{Content: body})
	if err := prepareWechatCards(article); err != nil || articleText(article, "content") != miniCard {
		t.Fatalf("outgoing card: %s, %v", articleText(article, "content"), err)
	}
	sent := []wxopen.OfficialArticle{article}
	if warning := cardWarning(sent, nil, 1); !strings.Contains(warning, "第 2 篇") {
		t.Fatal(warning)
	}
	if warning := cardWarning(sent, []wxopen.OfficialArticle{nil, article}, 1); warning != "" {
		t.Fatal(warning)
	}
	if warning := cardWarning(sent, []wxopen.OfficialArticle{nil, {}}, 1); !strings.Contains(warning, "小程序卡片") {
		t.Fatal(warning)
	}
	article["content"], _ = json.Marshal(strings.Replace(profileCard, "MzEyMw==", "wx0189abcd0189abcd", 1))
	if prepareWechatCards(article) == nil {
		t.Fatal("AppID used instead of profile id")
	}
	avatar := strings.Replace(profileCard, "data-id", `data-headimg="https://wx.qlogo.cn/mmopen/abc" data-id`, 1)
	if !strings.Contains(sanitizePlatformContent(avatar), "wx.qlogo.cn") {
		t.Fatal("lost avatar")
	}
}

func TestCompactCard(t *testing.T) {
	const avatar = `<img src="https://wx.qlogo.cn/mmopen/avatar">`
	const compact = `<a` + mpTarget + ` href="">` + avatar + `<strong>下单前</strong><span>先记一笔，再想想。</span></a>`
	for _, body := range []string{compact, strings.Replace(compact, avatar, "<span>下</span>", 1)} {
		if err := validateCards(body, true); err != nil {
			t.Fatal(err)
		}
		clean := sanitizePlatformContent(body)
		if canonicalWechatBody(clean) != canonicalWechatBody(body) {
			t.Fatal(clean)
		}
		article := platformWechatArticle(PlatformArticle{Content: clean})
		if err := prepareWechatCards(article); err != nil {
			t.Fatal(err)
		}
		sent := articleText(article, "content")
		if !strings.Contains(sent, "border-radius: 50%") || !strings.Contains(sent, mpTarget) || validateCards(sent, false) != nil {
			t.Fatal(sent)
		}
		if canonicalWechatBody(sent) != canonicalWechatBody(sanitizePlatformContent(sent)) {
			t.Fatal("cannot import the styled WeChat card into a platform draft")
		}
		if kind := changedCard(sent, strings.Replace(sent, "先记一笔", "换了", 1)); kind != "小程序小卡片" {
			t.Fatal(kind)
		}
		root := parsePlatformHTML(clean)
		renderWechatCards(root)
		if renderPlatformHTML(root) != sent {
			t.Fatal("platform push and direct save differ")
		}
	}
	for _, bad := range []string{
		strings.Replace(compact, "wx.qlogo.cn", "example.org", 1),
		strings.Replace(compact, "先记一笔，再想想。", " ", 1),
		strings.Replace(compact, "下单前", "<b>名称</b>", 1),
		strings.Replace(compact, "<img", `<img data-draft-asset="123"`, 1),
	} {
		if validateCards(bad, true) == nil {
			t.Fatal(bad)
		}
	}
}
