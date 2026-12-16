package officialcontent

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
	"golang.org/x/net/html"
)

const miniTag = "mp-miniprogram"
const profileTag = "mp-common-profile"
const miniApp = "data-miniprogram-appid"
const miniPath = "data-miniprogram-path"
const miniCover = "data-miniprogram-imageurl"

var miniAppID = regexp.MustCompile(`^wx[0-9a-zA-Z]{16}$`)
var miniPage = regexp.MustCompile(`^/?[a-zA-Z0-9_./-]+(\?[^[:space:]#]*)?$`)
var profileID = regexp.MustCompile(`^[a-zA-Z0-9+/]{4,64}={0,2}$`)

func isCard(n *html.Node) bool {
	return n.Type == html.ElementNode && (n.Data == miniTag || n.Data == profileTag ||
		n.Data == "a" && (platformAttribute(n, miniApp) != "" || platformAttribute(n, miniPath) != ""))
}

func cardAttribute(n *html.Node, attr html.Attribute) bool {
	switch n.Data {
	case profileTag:
		switch attr.Key {
		case "data-headimg":
			return validAvatar(attr.Val)
		case "data-pluginname":
			return attr.Val == "mpprofile"
		case "data-id", "data-nickname", "data-alias", "data-signature", "data-from", "data-is_biz_ban", "data-service_type", "data-verify_status":
			return true
		}
	case miniTag, "a":
		switch attr.Key {
		case miniApp, miniPath, "data-oa-name":
			return true
		case "data-oa-avatar":
			return validAvatar(attr.Val)
		case "data-miniprogram-title":
			return n.Data == miniTag
		case miniCover:
			return n.Data == miniTag && platformAssetID(n) == 0 && wechatContentImage(attr.Val)
		case "data-draft-asset":
			return n.Data == miniTag && platformAssetID(n) > 0
		case "href":
			return n.Data == "a" && (attr.Val == "" || publicContentURL(attr.Val))
		}
	}
	return false
}

func validAvatar(value string) bool {
	if value == "" || wechatContentImage(value) {
		return true
	}
	u, err := url.Parse(value)
	return err == nil && publicContentURL(value) && u.Hostname() == "wx.qlogo.cn"
}

func validCardImage(n *html.Node, key string, local bool) bool {
	if platformAttribute(n, "data-draft-asset") != "" {
		return local && platformAssetID(n) > 0
	}
	return wechatContentImage(platformAttribute(n, key)) || n.Data == "img" && wechatContentImage(platformAttribute(n, "data-src"))
}

func compactCard(n *html.Node) bool {
	if n.Data != "a" || platformAttribute(n, miniApp) == "" || n.FirstChild == nil {
		return false
	}
	icon, name, intro := n.FirstChild, n.FirstChild.NextSibling, n.LastChild
	plain := func(node *html.Node, tag string) bool {
		return node != nil && node.Type == html.ElementNode && node.Data == tag &&
			node.FirstChild != nil && node.FirstChild == node.LastChild && node.FirstChild.Type == html.TextNode &&
			strings.TrimSpace(node.FirstChild.Data) != ""
	}
	if !plain(name, "strong") || name.NextSibling != intro || !plain(intro, "span") {
		return false
	}
	if icon.Type == html.ElementNode && icon.Data == "img" {
		src := platformAttribute(icon, "src")
		return src != "" && validAvatar(src) && platformAttribute(icon, "data-draft-asset") == ""
	}
	initial, _ := utf8.DecodeRuneInString(name.FirstChild.Data)
	return plain(icon, "span") && icon.FirstChild.Data == string(initial)
}

func validateCards(body string, local bool) error {
	for n := range parsePlatformHTML(body).Descendants() {
		if !isCard(n) {
			continue
		}
		if n.Data == profileTag {
			id := platformAttribute(n, "data-id")
			if !profileID.MatchString(id) || miniAppID.MatchString(id) || strings.TrimSpace(platformAttribute(n, "data-nickname")) == "" || n.FirstChild != nil || !validAvatar(platformAttribute(n, "data-headimg")) {
				return InputError("请检查公众号名片的名称和标识")
			}
			continue
		}
		page := platformAttribute(n, miniPath)
		if !miniAppID.MatchString(platformAttribute(n, miniApp)) || !miniPage.MatchString(page) || strings.HasPrefix(page, "//") {
			return InputError("请检查小程序 AppID 和页面路径")
		}
		if n.Data == miniTag {
			title := strings.TrimSpace(platformAttribute(n, "data-miniprogram-title"))
			if title == "" || utf8.RuneCountInString(title) > 35 || !validCardImage(n, miniCover, local) || n.FirstChild != nil {
				return InputError("请检查小程序卡片标题和封面")
			}
			continue
		}
		if href := platformAttribute(n, "href"); href != "" && !publicContentURL(href) {
			return InputError("请检查小程序链接的备用地址")
		}
		if compactCard(n) {
			continue
		}
		child := n.FirstChild
		if child != nil && child.NextSibling == nil {
			if child.Type == html.TextNode && strings.TrimSpace(child.Data) != "" {
				continue
			}
			if child.Type == html.ElementNode && child.Data == "img" && validCardImage(child, "src", local) {
				continue
			}
		}
		return InputError("请检查小程序链接的文字、图片或小卡片内容")
	}
	return nil
}

// A compact card is a single mini program link. Only the outgoing copy needs inline styles.
func styleCompactCard(n *html.Node) {
	icon, name, intro := n.FirstChild, n.FirstChild.NextSibling, n.LastChild
	n.Attr = slices.DeleteFunc(n.Attr, func(a html.Attribute) bool {
		return a.Key != miniApp && a.Key != miniPath && a.Key != "href"
	})
	n.Attr = append(n.Attr, html.Attribute{Key: "style", Val: "display: block; overflow: hidden; box-sizing: border-box; max-width: 340px; margin: 14px auto; padding: 12px 14px; border: 1px solid #e7e7e7; border-radius: 7px; text-decoration: none; text-align: left; overflow-wrap: anywhere"})
	icon.Attr = slices.DeleteFunc(icon.Attr, func(a html.Attribute) bool { return a.Key != "src" })
	icon.Attr = append(icon.Attr, html.Attribute{Key: "style", Val: "float: left; width: 44px; height: 44px; border-radius: 50%; object-fit: cover; background: #33618b; color: white; text-align: center; font-size: 20px; line-height: 44px"})
	name.Attr = []html.Attribute{{Key: "style", Val: "display: block; margin-left: 54px; color: #222; font-size: 15px; line-height: 1.45; font-weight: 600"}}
	intro.Attr = []html.Attribute{{Key: "style", Val: "display: block; margin-left: 54px; margin-top: 4px; color: #777; font-size: 13px; line-height: 1.5"}}
}

func renderWechatCards(root *html.Node) {
	for n := range root.Descendants() {
		if compactCard(n) {
			styleCompactCard(n)
		} else if isCard(n) {
			n.Attr = slices.DeleteFunc(n.Attr, func(a html.Attribute) bool { return a.Key == "data-oa-name" || a.Key == "data-oa-avatar" })
		}
	}
}

func prepareWechatCards(article wxopen.OfficialArticle) error {
	body := articleText(article, "content")
	if err := validateCards(body, false); err != nil {
		return err
	}
	if strings.Contains(body, miniApp) {
		root := parsePlatformHTML(body)
		renderWechatCards(root)
		article["content"], _ = json.Marshal(renderPlatformHTML(root))
	}
	return nil
}

func cardContents(body string) []string {
	var result []string
	for n := range parsePlatformHTML(body).Descendants() {
		if isCard(n) {
			var out strings.Builder
			_ = html.Render(&out, n)
			result = append(result, canonicalWechatBody(out.String()))
		}
	}
	return result
}

func changedCard(sent, got string) string {
	before, after := cardContents(sent), cardContents(got)
	for i := 0; i < max(len(before), len(after)); i++ {
		if i < len(before) && i < len(after) && before[i] == after[i] {
			continue
		}
		var card string
		if i < len(before) {
			card = before[i]
		} else {
			card = after[i]
		}
		switch {
		case strings.HasPrefix(card, "<mp-miniprogram"):
			return "小程序卡片"
		case strings.HasPrefix(card, "<mp-common-profile"):
			return "公众号名片"
		case strings.Contains(card, "<strong"):
			return "小程序小卡片"
		case strings.Contains(card, "<img"):
			return "小程序图片"
		default:
			return "小程序文字"
		}
	}
	return ""
}

func cardWarning(sent, got []wxopen.OfficialArticle, offset int) string {
	for i, article := range sent {
		before := articleText(article, "content")
		index := offset + i
		if index >= len(got) {
			if len(cardContents(before)) > 0 {
				return fmt.Sprintf("第 %d 篇的卡片未能回读，请先核对微信草稿。", index+1)
			}
			continue
		}
		if kind := changedCard(before, articleText(got[index], "content")); kind != "" {
			return fmt.Sprintf("第 %d 篇的%s与提交内容不一致，请核对微信草稿。", index+1, kind)
		}
	}
	return ""
}
