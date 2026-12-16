package officialcontent

import (
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

var platformTags = []string{miniTag, profileTag, "p", "div", "span", "br", "b", "strong", "i", "em", "u", "s", "strike", "a", "ul", "ol", "li", "blockquote",
	"h1", "h2", "h3", "h4", "h5", "h6", "hr", "img", "code", "pre", "section", "table", "thead", "tbody", "tr", "td", "th"}

var platformLength = regexp.MustCompile(`^(0|[0-9]{1,3}(\.[0-9]{1,2})?(px|%|em)?)$`)
var platformColor = regexp.MustCompile(`^(#[0-9a-fA-F]{3,8}|[a-zA-Z]{1,20}|rgba?\([0-9., %]+\))$`)

var platformAccent = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
var platformBorder = regexp.MustCompile(`^[1-4]px solid (#[0-9a-fA-F]{6}|rgb\([0-9, ]+\))$`)

func publicContentURL(raw string) bool {
	uri, err := url.Parse(raw)
	return err == nil && (uri.Scheme == "https" || uri.Scheme == "http") && uri.Hostname() != "" && uri.User == nil
}

func wechatContentImage(raw string) bool {
	if !publicContentURL(raw) {
		return false
	}
	uri, _ := url.Parse(raw)
	return slices.Contains([]string{"mmbiz.qpic.cn", "mmbiz.qlogo.cn", "mmbiz.weixin.qq.com", "res.wx.qq.com"}, strings.ToLower(uri.Hostname()))
}

func platformStyle(style string) string {
	var kept []string
	var top string
	for _, item := range strings.Split(style, ";") {
		key, value, _ := strings.Cut(item, ":")
		key, value = strings.TrimSpace(strings.ToLower(key)), strings.TrimSpace(value)
		var valid bool
		switch key {
		case "text-align":
			valid = slices.Contains([]string{"left", "center", "right", "justify"}, value)
		case "font-family":
			valid = slices.Contains([]string{"serif", "sans-serif", "monospace", "KaiTi"}, value)
		case "border-block-start":
			// The top accent must follow the border shorthand, regardless of browser serialization order.
			if platformBorder.MatchString(value) {
				top = key + ": " + value
			}
		case "border", "border-left", "border-bottom":
			valid = platformBorder.MatchString(value)
		case "padding":
			valid = slices.Contains([]string{"12px", "13px 15px", "12px 12px 11px 38px", "12px 14px"}, value)
		case "color", "background-color":
			valid = platformColor.MatchString(value)
		case "line-height", "font-size", "margin-top", "margin-bottom", "width", "max-width", "height", "letter-spacing":
			valid = platformLength.MatchString(value)
		}
		if valid {
			kept = append(kept, key+": "+value)
		}
	}
	if top != "" {
		kept = append(kept, top)
	}
	return strings.Join(kept, "; ")
}

func parsePlatformHTML(body string) *html.Node {
	root := &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div}
	nodes, err := html.ParseFragment(strings.NewReader(body), root)
	if err == nil {
		for _, node := range nodes {
			root.AppendChild(node)
		}
	}
	return root
}

func renderPlatformHTML(root *html.Node) string {
	var out strings.Builder
	for child := root.FirstChild; child != nil; child = child.NextSibling {
		_ = html.Render(&out, child) // strings.Builder cannot fail
	}
	return out.String()
}

func platformAttribute(node *html.Node, key string) string {
	for _, attr := range node.Attr {
		if attr.Key == key && attr.Namespace == "" {
			return attr.Val
		}
	}
	return ""
}

func platformAssetID(node *html.Node) int64 {
	id, _ := strconv.ParseInt(platformAttribute(node, "data-draft-asset"), 10, 64)
	return max(0, id)
}

func sanitizePlatformContent(body string) string {
	root := parsePlatformHTML(body)
	cleanPlatformChildren(root)
	return renderPlatformHTML(root)
}

func cleanPlatformChildren(parent *html.Node) {
	for node := parent.FirstChild; node != nil; {
		next := node.NextSibling
		if node.Type == html.CommentNode || node.Type == html.ElementNode &&
			(node.Namespace != "" || slices.Contains([]string{"script", "style", "iframe", "object", "template"}, node.Data)) {
			parent.RemoveChild(node)
		} else if node.Type == html.ElementNode {
			cleanPlatformChildren(node)
			switch {
			case !slices.Contains(platformTags, node.Data):
				for node.FirstChild != nil {
					child := node.FirstChild
					node.RemoveChild(child)
					parent.InsertBefore(child, node)
				}
				parent.RemoveChild(node)
			default:
				cleanPlatformAttributes(node)
			}
		}
		node = next
	}
}

func cleanPlatformAttributes(node *html.Node) {
	if isCard(node) {
		styledCompact := platformAttribute(node, "style") != "" && compactCard(node)
		node.Attr = slices.DeleteFunc(node.Attr, func(attr html.Attribute) bool {
			return attr.Namespace != "" || !cardAttribute(node, attr)
		})
		// Import our own WeChat markup without allowing arbitrary CSS.
		if styledCompact {
			styleCompactCard(node)
		}
		return
	}
	assetID := platformAssetID(node)
	image := platformAttribute(node, "src")
	if lazy := platformAttribute(node, "data-src"); !wechatContentImage(image) && wechatContentImage(lazy) {
		image = lazy
	}
	kept := make([]html.Attribute, 0, len(node.Attr))
	for _, attr := range node.Attr {
		if attr.Namespace != "" {
			continue
		}
		switch attr.Key {
		case "style":
			if style := platformStyle(attr.Val); style != "" {
				kept = append(kept, html.Attribute{Key: "style", Val: style})
			}
		case "data-oa-preset":
			if node.Data == "p" && slices.Contains([]string{"lead", "blockquote", "callout"}, attr.Val) {
				kept = append(kept, attr)
			}
		case "data-oa-accent":
			if node.Data == "p" && platformAccent.MatchString(attr.Val) {
				kept = append(kept, attr)
			}
		case "href":
			if node.Data == "a" && publicContentURL(attr.Val) {
				kept = append(kept, attr)
			}
		case "alt", "title", "width", "height":
			if node.Data == "img" {
				kept = append(kept, attr)
			}
		}
	}
	if node.Data == "img" {
		switch {
		case assetID > 0:
			kept = append(kept, html.Attribute{Key: "data-draft-asset", Val: strconv.FormatInt(assetID, 10)})
		case wechatContentImage(image) || compactCard(node.Parent):
			kept = append(kept, html.Attribute{Key: "src", Val: image})
		default:
			node.Parent.RemoveChild(node)
			return
		}
	}
	node.Attr = kept
}

func walkPlatformImages(node *html.Node, visit func(*html.Node) error) error {
	if node.Type == html.ElementNode && (node.Data == "img" || node.Data == miniTag) {
		if err := visit(node); err != nil {
			return err
		}
	}
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if err := walkPlatformImages(child, visit); err != nil {
			return err
		}
	}
	return nil
}

func platformContentAssetIDs(body string) []int64 {
	if !strings.Contains(body, "data-draft-asset") {
		return nil
	}
	var ids []int64
	_ = walkPlatformImages(parsePlatformHTML(body), func(node *html.Node) error {
		if id := platformAssetID(node); id != 0 {
			ids = append(ids, id)
		}
		return nil
	})
	return ids
}

// WeChat does not receive the editor stylesheet. Materialize decorations only on the outgoing copy.
func renderWechatPresets(root *html.Node) {
	for node := range root.Descendants() {
		if node.Type != html.ElementNode || node.Data != "p" && !strings.HasPrefix(node.Data, "h") {
			continue
		}
		preset := platformAttribute(node, "data-oa-preset")
		accent := platformAttribute(node, "data-oa-accent")
		style := platformAttribute(node, "style")
		if preset == "" && accent == "" && !strings.Contains(style, "border-block-start:") {
			continue
		}
		node.Attr = slices.DeleteFunc(node.Attr, func(attr html.Attribute) bool {
			return attr.Key == "data-oa-preset" || attr.Key == "data-oa-accent" || attr.Key == "style"
		})
		style = strings.ReplaceAll(style, "border-block-start:", "border-top:")
		switch preset {
		case "lead":
			style += "; font-weight: 600"
		case "blockquote":
			if !platformAccent.MatchString(accent) {
				accent = "#247568"
			}
			mark := &html.Node{Type: html.ElementNode, Data: "span", DataAtom: atom.Span,
				Attr: []html.Attribute{{Key: "style", Val: "float: left; margin-left: -32px; font-family: Georgia, serif; font-size: 41px; line-height: 1; color: " + accent}}}
			mark.AppendChild(&html.Node{Type: html.TextNode, Data: "“"})
			node.InsertBefore(mark, node.FirstChild)
		}
		if style != "" {
			node.Attr = append(node.Attr, html.Attribute{Key: "style", Val: style})
		}
	}
}
