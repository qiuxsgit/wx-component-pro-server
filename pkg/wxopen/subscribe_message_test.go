package wxopen_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func TestSubscribeEndpoints(t *testing.T) {
	const prefix = "/wxaapi/newtmpl/"
	steps := []struct{ method, path, body, reply string }{
		{"GET", prefix + "getcategory?access_token=account", "", `{"errcode":0,"data":[{"id":616,"name":"公交"}]}`},
		{"GET", prefix + "getpubtemplatetitles?access_token=account&ids=616&limit=20&start=5", "", `{"errcode":0,"count":55,"data":[{"tid":99,"title":"付款","type":2,"categoryId":"616"},{"tid":100,"type":3,"categoryId":616}]}`},
		{"GET", prefix + "getpubtemplatekeywords?access_token=account&tid=99", "", `{"errcode":0,"data":[{"kid":4,"name":"物品","rule":"thing","example":"茶"}]}`},
		{"POST", prefix + "addtemplate?access_token=account", `{"tid":"99","kidList":[4,1],"sceneDesc":"付款"}`, `{"errcode":0,"priTmplId":"private"}`},
		{"GET", prefix + "gettemplate?access_token=account", "", `{"errcode":0,"data":[{"priTmplId":"private","title":"付款","type":2,"content":"{{phrase1.DATA}}","example":"成功","keywordEnumValueList":[{"keywordCode":"phrase1","enumValueList":["成功","失败"]},{"keywordCode":"phrase2","enumValueList":null},{"keywordCode":"phrase3","enumValueList":[]}]}]}`},
		{"POST", "/cgi-bin/message/subscribe/send?access_token=account", `{"touser":"user","template_id":"private","data":{"phrase1":{"value":"成功"}},"page":"index?foo=bar","miniprogram_state":"trial","lang":"zh_CN"}`, `{"errcode":0}`},
		{"POST", prefix + "deltemplate?access_token=account", `{"priTmplId":"private"}`, `{"errcode":0}`},
	}
	i := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s := steps[i]
		i++
		body, _ := io.ReadAll(r.Body)
		if s.method != r.Method || s.path != r.RequestURI || s.body != string(body) {
			t.Errorf("unexpected %s %s %s", r.Method, r.RequestURI, body)
		}
		_, _ = fmt.Fprint(w, s.reply)
	}))
	defer server.Close()
	c := wxopen.NewClient(wxopen.WithBaseURL(server.URL))
	ctx := t.Context()
	cats, err := c.SubscribeCategories(ctx, "account")
	if err != nil || cats.Total != 1 || cats.Items[0].ID != 616 {
		t.Fatal(cats, err)
	}
	titles, err := c.PublicTemplates(ctx, "account", 616, 5, 20)
	if err != nil || titles.Total != 55 || titles.Items[0].TID != "99" || titles.Items[0].CategoryID != 616 || titles.Items[1].CategoryID != 616 {
		t.Fatal(titles, err)
	}
	keys, err := c.TemplateKeywords(ctx, "account", "99")
	if err != nil || keys.Total != 1 || keys.Items[0].Rule != "thing" {
		t.Fatal(keys, err)
	}
	id, err := c.AddSubscribeTemplate(ctx, "account", "99", []int{4, 1}, "付款")
	if err != nil || id != "private" {
		t.Fatal(id, err)
	}
	list, err := c.SubscribeTemplates(ctx, "account")
	if err != nil || list.Total != 1 || list.Items[0].TemplateID != id || len(list.Items[0].Enums) != 1 || list.Items[0].Enums["phrase1"][0] != "成功" {
		t.Fatal(list, err)
	}
	err = c.SendSubscribeMessage(ctx, "account", wxopen.SubscribeMessage{ToUser: "user", TemplateID: id, Data: map[string]wxopen.MessageValue{"phrase1": {Value: "成功"}}, Page: "index?foo=bar", MiniprogramState: "trial", Lang: "zh_CN"})
	if err != nil {
		t.Fatal(err)
	}
	if err = c.DeleteSubscribeTemplate(ctx, "account", id); err != nil || i != len(steps) {
		t.Fatal(i, err)
	}
}

func TestSubscribeWriteReceipts(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.URL.Query().Get("access_token"))
	}))
	defer server.Close()
	c := wxopen.NewClient(wxopen.WithBaseURL(server.URL))
	for _, reply := range []string{`{"priTmplId":"id"}`, `{"errcode":null}`, `{"errcode":"0"}`, `{"errcode":0}{}`} {
		if _, err := c.AddSubscribeTemplate(t.Context(), reply, "1", []int{1, 2}, "付款"); err != wxopen.ErrSubscribeResponse {
			t.Fatal(reply, err)
		}
		if err := c.DeleteSubscribeTemplate(t.Context(), reply, "id"); err != wxopen.ErrSubscribeResponse {
			t.Fatal(reply, err)
		}
	}
	if _, err := c.AddSubscribeTemplate(t.Context(), `{"errcode":0}`, "1", []int{1, 2}, "付款"); err != wxopen.ErrSubscribeResponse {
		t.Fatal(err)
	}
}
