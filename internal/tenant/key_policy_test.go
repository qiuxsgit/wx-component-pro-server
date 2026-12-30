package tenant

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestKeyDecision(t *testing.T) {
	actions := []KeyAction{
		"mp:Code2Session", "user:GetUnionID", "mp:SendSubscribeMessage",
		"oa:SendSubscribeNotification", "oa:SendTemplateMessage", "mp:MessageTarget",
		"wechat:GetAccessToken",
	}
	if !slices.Equal(KeyActions(), actions) {
		t.Fatal(KeyActions())
	}

	for _, action := range actions {
		t.Run(string(action), func(t *testing.T) {
			allow := KeyStatement{Effect: "Allow", Action: []KeyAction{action}}
			deny := KeyStatement{Effect: "Deny", Action: []KeyAction{action}}
			rule := func(code string, statements ...KeyStatement) KeyRule {
				return KeyRule{Code: code, Document: KeyDocument{Version: "1", Statement: statements}}
			}
			grant := rule("Grant", allow)
			block := rule("Block", deny)
			for _, tc := range []struct {
				rules    []KeyRule
				allowed  bool
				deniedBy []string
			}{
				{nil, false, nil},
				{[]KeyRule{grant}, true, nil},
				{[]KeyRule{block}, false, []string{"Block"}},
				{[]KeyRule{grant, block}, false, []string{"Block"}},
				{[]KeyRule{block, grant}, false, []string{"Block"}},
				{[]KeyRule{rule("Conflict", allow, deny)}, false, []string{"Conflict"}},
				{[]KeyRule{rule("Conflict", deny, allow)}, false, []string{"Conflict"}},
				{[]KeyRule{rule("Other", deny, deny), grant, block, block}, false, []string{"Block", "Other"}},
			} {
				d := DecideKeyAction(tc.rules, action)
				if d.Allowed != tc.allowed || !slices.Equal(d.DeniedBy, tc.deniedBy) {
					t.Errorf("rules %+v: decision %+v", tc.rules, d)
				}
			}
		})
	}

	send := KeyRule{Code: "MessageSend", Document: KeyDocument{Version: "1", Statement: []KeyStatement{
		{Effect: "Allow", Action: []KeyAction{"mp:SendSubscribeMessage", "oa:SendSubscribeNotification", "oa:SendTemplateMessage"}},
	}}}
	deny, err := ParseKeyDocument([]byte(`{"Version":"1","Statement":[{"Effect":"Deny","Action":["oa:SendTemplateMessage"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	// 调用方只传入当前密钥和 AppID 命中的策略。
	byApp := map[string][]KeyRule{
		"wx_demo_0101": {send},
		"wx_demo_0202": {send, {Code: "DenyTemplate", Document: deny}},
		"wx_demo_0303": {{Code: "MessageTarget", Document: KeyDocument{Version: "1", Statement: []KeyStatement{
			{Effect: "Allow", Action: []KeyAction{"mp:MessageTarget"}},
		}}}},
	}
	d := DecideKeyAction(byApp["wx_demo_0202"], "oa:SendTemplateMessage")
	if d.Allowed || !slices.Equal(d.DeniedBy, []string{"DenyTemplate"}) {
		t.Fatal(d)
	}
	for app, allowed := range map[string][]KeyAction{
		"wx_demo_0101": {"mp:SendSubscribeMessage", "oa:SendSubscribeNotification", "oa:SendTemplateMessage"},
		"wx_demo_0202": {"mp:SendSubscribeMessage", "oa:SendSubscribeNotification"},
		"wx_demo_0303": {"mp:MessageTarget"},
	} {
		for _, action := range actions {
			if DecideKeyAction(byApp[app], action).Allowed != slices.Contains(allowed, action) {
				t.Errorf("%s: %s", app, action)
			}
		}
	}
}

func TestKeyDocument(t *testing.T) {
	raw := `{"Statement":[{"Action":["mp:MessageTarget","mp:Code2Session"],"Effect":"Allow"},
		{"Effect":"Deny","Action":["mp:MessageTarget"]}],"Version":"1"}`
	want := KeyDocument{Version: "1", Statement: []KeyStatement{
		{Effect: "Allow", Action: []KeyAction{"mp:MessageTarget", "mp:Code2Session"}},
		{Effect: "Deny", Action: []KeyAction{"mp:MessageTarget"}},
	}}
	got, err := ParseKeyDocument([]byte(raw))
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, %v", got, err)
	}
	data, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if roundTrip, err := ParseKeyDocument(data); err != nil || !reflect.DeepEqual(roundTrip, want) {
		t.Fatalf("round trip: %+v, %v", roundTrip, err)
	}

	for name, invalid := range map[string]string{
		"trailing":            raw + "{}",
		"truncated":           strings.TrimSuffix(raw, "}"),
		"wrong version":       strings.Replace(raw, `"1"`, `"2"`, 1),
		"version type":        strings.Replace(raw, `"1"`, "1", 1),
		"case":                strings.Replace(raw, "Version", "version", 1),
		"unknown field":       strings.Replace(raw, "Version", `Resource":"*","Version`, 1),
		"duplicate field":     strings.Replace(raw, "Version", `Version":"1","Version`, 1),
		"empty":               `{"Version":"1","Statement":[]}`,
		"null":                `{"Version":"1","Statement":null}`,
		"empty statement":     `{"Version":"1","Statement":[{}]}`,
		"unknown condition":   strings.Replace(raw, "Effect", `Condition":{},"Effect`, 1),
		"case effect":         strings.Replace(raw, "Effect", "effect", 1),
		"case action":         strings.Replace(raw, "Action", "action", 1),
		"duplicate effect":    strings.Replace(raw, "Effect", `Effect":"Deny","Effect`, 1),
		"duplicate action":    strings.Replace(raw, "Action", `Action":["mp:Code2Session"],"Action`, 1),
		"bad effect":          strings.Replace(raw, "Allow", "allow", 1),
		"empty actions":       strings.Replace(raw, `["mp:MessageTarget"]`, "[]", 1),
		"non-array":           strings.Replace(raw, `["mp:MessageTarget"]`, `"mp:MessageTarget"`, 1),
		"duplicate operation": strings.Replace(raw, "mp:Code2Session", "mp:MessageTarget", 1),
		"unknown action":      strings.Replace(raw, "mp:Code2Session", "mp:code2session", 1),
		"wildcard":            strings.Replace(raw, "mp:Code2Session", "mp:*", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseKeyDocument([]byte(invalid)); err == nil {
				t.Errorf("accepted %s", invalid)
			}
		})
	}
}
