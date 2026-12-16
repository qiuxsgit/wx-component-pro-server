package wxopen

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

const menuNotFound = 46003

type MenuButton struct {
	Type      string       `json:"type,omitempty"`
	Name      string       `json:"name"`
	Key       string       `json:"key,omitempty"`
	URL       string       `json:"url,omitempty"`
	AppID     string       `json:"appid,omitempty"`
	PagePath  string       `json:"pagepath,omitempty"`
	MediaID   OfficialID   `json:"media_id,omitempty"`
	ArticleID OfficialID   `json:"article_id,omitempty"`
	SubButton []MenuButton `json:"sub_button,omitempty"`
	extra     map[string]json.RawMessage
}

type MenuRule struct {
	TagID              OfficialID `json:"tag_id,omitempty"`
	ClientPlatformType OfficialID `json:"client_platform_type,omitempty"`
	extra              map[string]json.RawMessage
}

type Menu struct {
	Button      []MenuButton `json:"button"`
	MatchRule   *MenuRule    `json:"matchrule,omitempty"`
	MenuID      OfficialID   `json:"menuid,omitempty"`
	Unsupported bool         `json:"unsupported,omitempty"`
	extra       map[string]json.RawMessage
}

type MenuList struct {
	Menu            *Menu  `json:"menu,omitempty"`
	ConditionalMenu []Menu `json:"conditionalmenu,omitempty"`
}

// CurrentMenu preserves the current menu, including the legacy sub_button.list
// wrapper, value fields and embedded news records used by the public platform.
type CurrentMenu struct {
	IsMenuOpen   bool            `json:"is_menu_open"`
	SelfMenuInfo json.RawMessage `json:"selfmenu_info,omitempty"`
}

type MenuTag struct {
	ID   OfficialID `json:"id"`
	Name string     `json:"name"`
}

// Unknown fields from a WeChat response are retained for display and revision
// tracking, and signal that the corresponding menu cannot be imported safely.
func (b MenuButton) HasUnknownFields() bool { return len(b.extra) != 0 }
func (r MenuRule) HasUnknownFields() bool   { return len(r.extra) != 0 }
func (m Menu) HasUnknownFields() bool       { return len(m.extra) != 0 }

func (b *MenuButton) UnmarshalJSON(data []byte) error {
	type wire MenuButton
	var decoded wire
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	extra, err := menuExtra(data, "type", "name", "key", "url", "appid", "pagepath", "media_id", "article_id", "sub_button")
	decoded.extra = extra
	*b = MenuButton(decoded)
	return err
}

func (b MenuButton) MarshalJSON() ([]byte, error) {
	type wire MenuButton
	return marshalMenuFields(wire(b), b.extra)
}

func (r *MenuRule) UnmarshalJSON(data []byte) error {
	type wire MenuRule
	var decoded wire
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	extra, err := menuExtra(data, "tag_id", "client_platform_type")
	decoded.extra = extra
	*r = MenuRule(decoded)
	return err
}

func (r MenuRule) MarshalJSON() ([]byte, error) {
	type wire MenuRule
	return marshalMenuFields(wire(r), r.extra)
}

func (m *Menu) UnmarshalJSON(data []byte) error {
	type wire Menu
	var decoded wire
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	extra, err := menuExtra(data, "button", "matchrule", "menuid", "unsupported")
	decoded.extra = extra
	*m = Menu(decoded)
	return err
}

func (m Menu) MarshalJSON() ([]byte, error) {
	type wire Menu
	return marshalMenuFields(wire(m), m.extra)
}

func menuExtra(data []byte, known ...string) (map[string]json.RawMessage, error) {
	var extra map[string]json.RawMessage
	if err := json.Unmarshal(data, &extra); err != nil {
		return nil, err
	}
	for _, key := range known {
		delete(extra, key)
	}
	if len(extra) == 0 {
		return nil, nil
	}
	return extra, nil
}

func marshalMenuFields(value any, extra map[string]json.RawMessage) ([]byte, error) {
	raw, err := json.Marshal(value)
	if err != nil || len(extra) == 0 {
		return raw, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	for key, value := range extra {
		fields[key] = value
	}
	return json.Marshal(fields)
}

func (c *Client) GetMenus(ctx context.Context, token string) (MenuList, error) {
	var out MenuList
	err := c.menuJSON(ctx, token, "menu/get", nil, &out)
	var api *APIError
	if errors.As(err, &api) && api.ErrCode == menuNotFound {
		return MenuList{}, nil
	}
	if err != nil {
		return MenuList{}, err
	}
	if out.Menu == nil || len(out.Menu.Button) == 0 {
		return MenuList{}, errors.New("微信 menu/get 响应缺少默认菜单按钮")
	}
	for _, menu := range out.ConditionalMenu {
		if strings.TrimSpace(string(menu.MenuID)) == "" || len(menu.Button) == 0 {
			return MenuList{}, errors.New("微信 menu/get 响应缺少个性化菜单 ID 或按钮")
		}
	}
	return out, nil
}

func (c *Client) CurrentMenu(ctx context.Context, token string) (CurrentMenu, error) {
	var out struct {
		Open *int            `json:"is_menu_open"`
		Info json.RawMessage `json:"selfmenu_info"`
	}
	if err := c.menuJSON(ctx, token, "get_current_selfmenu_info", nil, &out); err != nil {
		return CurrentMenu{}, err
	}
	if out.Open == nil || (*out.Open != 0 && *out.Open != 1) {
		return CurrentMenu{}, errors.New("微信当前菜单响应缺少有效的开关状态")
	}
	if *out.Open == 1 {
		var info struct {
			Button []json.RawMessage `json:"button"`
		}
		if err := json.Unmarshal(out.Info, &info); err != nil || len(info.Button) == 0 {
			return CurrentMenu{}, errors.New("微信当前菜单响应缺少菜单按钮")
		}
	}
	return CurrentMenu{IsMenuOpen: *out.Open == 1, SelfMenuInfo: out.Info}, nil
}

func (c *Client) CreateMenu(ctx context.Context, token string, buttons []MenuButton) error {
	return c.menuWrite(ctx, token, "menu/create", Menu{Button: buttons})
}

func (c *Client) AddConditional(ctx context.Context, token string, buttons []MenuButton, rule MenuRule) (OfficialID, error) {
	var out struct {
		MenuID OfficialID `json:"menuid"`
		Code   int        `json:"errcode"`
	}
	err := c.menuJSON(ctx, token, "menu/addconditional", Menu{Button: buttons, MatchRule: &rule}, &out)
	if err != nil {
		return "", err
	}
	if out.Code != 0 {
		return "", &APIError{ErrCode: out.Code}
	}
	if strings.TrimSpace(string(out.MenuID)) == "" {
		return "", errors.New("微信未返回新建的个性化菜单 ID")
	}
	return out.MenuID, nil
}

func (c *Client) DeleteConditional(ctx context.Context, token string, id OfficialID) error {
	return c.menuWrite(ctx, token, "menu/delconditional", map[string]OfficialID{"menuid": id})
}

func (c *Client) DeleteMenu(ctx context.Context, token string) error {
	// WeChat uses GET for this destructive operation. Avoid automatic retries
	// on reused connections and prevent redirects from sending it again.
	hc := *c.hc
	hc.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	transport := hc.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	if standard, ok := transport.(*http.Transport); ok {
		single := standard.Clone()
		single.DisableKeepAlives = true
		hc.Transport = single
		defer single.CloseIdleConnections()
	}
	once := Client{baseURL: c.baseURL, hc: &hc}
	return once.menuWrite(ctx, token, "menu/delete", nil)
}

func (c *Client) TryMatch(ctx context.Context, token, userID string) (Menu, error) {
	var out Menu
	if err := c.menuJSON(ctx, token, "menu/trymatch", map[string]string{"user_id": userID}, &out); err != nil {
		return Menu{}, redactMenuError(err, userID)
	}
	if len(out.Button) == 0 {
		return Menu{}, errors.New("微信匹配菜单响应缺少按钮")
	}
	return out, nil
}

func (c *Client) MenuTags(ctx context.Context, token string) ([]MenuTag, error) {
	var out struct {
		Tags []MenuTag `json:"tags"`
	}
	if err := c.menuJSON(ctx, token, "tags/get", nil, &out); err != nil {
		return nil, err
	}
	if out.Tags == nil {
		return nil, errors.New("微信菜单标签响应缺少标签列表")
	}
	for _, tag := range out.Tags {
		if tag.ID == "" || tag.Name == "" {
			return nil, errors.New("微信菜单标签响应缺少标签 ID 或名称")
		}
	}
	return out.Tags, nil
}

func (c *Client) menuWrite(ctx context.Context, token, endpoint string, input any) error {
	var out struct {
		Code *int `json:"errcode"`
	}
	if err := c.menuJSON(ctx, token, endpoint, input, &out); err != nil {
		return err
	}
	if out.Code == nil {
		return fmt.Errorf("微信 %s 响应缺少操作结果", endpoint)
	}
	if *out.Code != 0 {
		return &APIError{ErrCode: *out.Code}
	}
	return nil
}

func (c *Client) menuJSON(ctx context.Context, token, endpoint string, input, output any) error {
	if input == nil {
		return redactMenuError(c.GetJSON(ctx, "/cgi-bin/"+endpoint, url.Values{"access_token": {token}}, output), token)
	}
	return redactMenuError(c.officialJSON(ctx, token, endpoint, input, output), token)
}

func redactMenuError(err error, value string) error {
	var api *APIError
	if value != "" && errors.As(err, &api) && strings.Contains(api.ErrMsg, value) {
		return &APIError{ErrCode: api.ErrCode, ErrMsg: strings.ReplaceAll(api.ErrMsg, value, "[已隐藏]")}
	}
	return err
}
