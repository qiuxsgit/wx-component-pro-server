package officialmenu

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func TestMenuValidation(t *testing.T) {
	click := wxopen.MenuButton{Type: "click", Name: "入口", Key: "open"}
	maximum := wxopen.MenuButton{Name: strings.Repeat("名", 5) + "a", SubButton: []wxopen.MenuButton{
		{Type: "click", Name: strings.Repeat("名", 20), Key: strings.Repeat("a", 128)}, click, click, click, click,
	}}
	for _, tc := range []struct {
		name                         string
		buttons                      []wxopen.MenuButton
		invalidDraft, invalidPublish bool
	}{
		{"3x5 exact byte limits", []wxopen.MenuButton{maximum, maximum, maximum}, false, false},
		{"empty workspace copy", nil, false, true},
		{"blank item", []wxopen.MenuButton{{}}, false, true},
		{"blank name", []wxopen.MenuButton{{Name: "  ", Type: "click", Key: "open"}}, false, true},
		{"root name above 16 bytes", []wxopen.MenuButton{{Name: strings.Repeat("名", 5) + "ab"}}, true, true},
		{"child name above 60 bytes", []wxopen.MenuButton{{Name: "菜单", SubButton: []wxopen.MenuButton{{Name: strings.Repeat("名", 20) + "a"}}}}, true, true},
		{"too many roots", []wxopen.MenuButton{click, click, click, click}, true, true},
		{"too many children", []wxopen.MenuButton{{Name: "菜单", SubButton: []wxopen.MenuButton{click, click, click, click, click, click}}}, true, true},
		{"third level", []wxopen.MenuButton{{Name: "菜单", SubButton: []wxopen.MenuButton{maximum}}}, true, true},
		{"parent with type", []wxopen.MenuButton{{Name: "菜单", Type: "click", SubButton: []wxopen.MenuButton{click}}}, true, true},
		{"parent with key", []wxopen.MenuButton{{Name: "菜单", Key: "unused", SubButton: []wxopen.MenuButton{click}}}, true, true},
		{"action left incomplete", []wxopen.MenuButton{{Name: "菜单", Type: "miniprogram", AppID: "wx-id"}}, false, true},
		{"unknown action", []wxopen.MenuButton{{Name: "菜单", Type: "view_limited", MediaID: "legacy-id"}}, true, true},
		{"key too long", []wxopen.MenuButton{{Name: "菜单", Type: "location_select", Key: strings.Repeat("a", 129)}}, true, true},
		{"URL maximum", []wxopen.MenuButton{{Name: "菜单", Type: "view", URL: "https://example.com/" + strings.Repeat("a", 1024-len("https://example.com/"))}}, false, false},
		{"URL too long", []wxopen.MenuButton{{Name: "菜单", Type: "view", URL: strings.Repeat("a", 1025)}}, true, true},
		{"URL scheme", []wxopen.MenuButton{{Name: "菜单", Type: "view", URL: "ftp://example.com"}}, false, true},
		{"URL host", []wxopen.MenuButton{{Name: "菜单", Type: "view", URL: "http://"}}, false, true},
		{"unrelated action field", []wxopen.MenuButton{{Name: "菜单", Type: "click", Key: "active", URL: "https://example.com"}}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := Draft{Kind: KindDefault, Button: tc.buttons}
			checkMenuValidation(t, d, false, tc.invalidDraft)
			checkMenuValidation(t, d, true, tc.invalidPublish)
		})
	}
	for _, button := range []wxopen.MenuButton{
		click,
		{Type: "scancode_push", Key: "scan"},
		{Type: "scancode_waitmsg", Key: "scan"},
		{Type: "pic_sysphoto", Key: "photo"},
		{Type: "pic_photo_or_album", Key: "photo"},
		{Type: "pic_weixin", Key: "photo"},
		{Type: "location_select", Key: "location"},
		{Type: "view", URL: "http://example.com"},
		{Type: "miniprogram", URL: "https://example.com", AppID: "wx-id", PagePath: "pages/index"},
		{Type: "media_id", MediaID: "permanent"},
		{Type: "article_id", ArticleID: "published"},
		{Type: "article_view_limited", ArticleID: "published"},
	} {
		t.Run(button.Type, func(t *testing.T) {
			button.Name = "入口"
			checkMenuValidation(t, Draft{Kind: KindDefault, Button: []wxopen.MenuButton{button}}, true, false)
			blank := wxopen.MenuButton{Name: button.Name, Type: button.Type}
			checkMenuValidation(t, Draft{Kind: KindDefault, Button: []wxopen.MenuButton{blank}}, false, false)
			checkMenuValidation(t, Draft{Kind: KindDefault, Button: []wxopen.MenuButton{blank}}, true, true)
		})
	}
	for _, tc := range []struct {
		name, kind                   string
		rule                         *wxopen.MenuRule
		invalidDraft, invalidPublish bool
	}{
		{"default has rule", KindDefault, &wxopen.MenuRule{TagID: "1"}, true, true},
		{"unknown kind", "unknown", nil, true, true},
		{"pending rule", KindConditional, nil, false, true},
		{"empty rule", KindConditional, &wxopen.MenuRule{}, false, true},
		{"tag only with large ID", KindConditional, &wxopen.MenuRule{TagID: "1234567890123456789012345"}, false, false},
		{"iOS only", KindConditional, &wxopen.MenuRule{ClientPlatformType: "1"}, false, false},
		{"Android and tag", KindConditional, &wxopen.MenuRule{TagID: "2", ClientPlatformType: "2"}, false, false},
		{"others", KindConditional, &wxopen.MenuRule{ClientPlatformType: "3"}, false, false},
		{"unknown platform", KindConditional, &wxopen.MenuRule{ClientPlatformType: "4"}, true, true},
		{"zero platform", KindConditional, &wxopen.MenuRule{ClientPlatformType: "0"}, true, true},
		{"not a positive tag", KindConditional, &wxopen.MenuRule{TagID: "-1"}, true, true},
		{"non-numeric tag", KindConditional, &wxopen.MenuRule{TagID: "1a"}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := Draft{Name: "菜单", Kind: tc.kind, Button: []wxopen.MenuButton{click}, MatchRule: tc.rule}
			checkMenuValidation(t, d, false, tc.invalidDraft)
			checkMenuValidation(t, d, true, tc.invalidPublish)
		})
	}
}

func TestMenuValidationRejectsUnsupportedWeChatFields(t *testing.T) {
	for _, raw := range []string{
		`{"kind":"default","button":[{"name":"入口","type":"click","key":"a","value":{"id":1}}]}`,
		`{"kind":"conditional","button":[{"name":"入口","type":"click","key":"a"}],"matchrule":{"tag_id":"1","country":"CN"}}`,
	} {
		var draft Draft
		if err := json.Unmarshal([]byte(raw), &draft); err != nil {
			t.Fatal(err)
		}
		checkMenuValidation(t, draft, false, true)
	}
}

func checkMenuValidation(t *testing.T, d Draft, publish, invalid bool) {
	t.Helper()
	err := validate(d, publish)
	if invalid && !errors.Is(err, ErrInvalidDraft) || !invalid && err != nil {
		t.Fatalf("publish %t, invalid %t: %v", publish, invalid, err)
	}
}
