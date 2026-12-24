//go:build integration

package project

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/filestorage"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func TestProjectIcon(t *testing.T) {
	s, owner, member := fixture(t)
	ctx := t.Context()
	var target atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v2/read/url/"):
			_, _ = fmt.Fprintf(w, `{"code":0,"data":{"val":%q}}`, "http://"+r.Host+"/"+target.Load().(string))
		case strings.HasPrefix(r.URL.Path, "/alioss/objects/"):
			_, _ = fmt.Fprintf(w, `{"code":0,"data":{"fileId":%s,"contentType":"image/png","fileSize":123,"imageMetadata":{"format":"png","imageWidth":"4","imageHeight":"3"}}}`, strings.Split(r.URL.Path, "/")[3])
		default:
			t.Errorf("unexpected file proxy request %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	s.Storage = testdb.FileStorage(t, s.DB, srv.URL)
	service, err := s.Storage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	bind := func(p *Project, icon bool) filestorage.File {
		scope, err := s.UploadScope(ctx, owner, p.ID, icon, "a.png")
		if err != nil {
			t.Fatal(err)
		}
		form, err := service.Prepare(ctx, scope, filestorage.Request{Name: "a.png", ContentType: "image/png", Size: 123})
		if err != nil {
			t.Fatal(err)
		}
		target.Store(scope.Dir + "/" + form.Ticket + "-abc.png")
		key := "9007199254740993"
		if !icon {
			key = "9007199254740994"
		}
		file, err := service.Confirm(ctx, scope, filestorage.Receipt{Ticket: form.Ticket, Key: key})
		if err != nil {
			t.Fatal(err)
		}
		p.IconStorageID, p.IconTicket = &file.ID, form.Ticket
		return file
	}
	p := Project{Name: "产品"}
	f := bind(&p, true)
	if err := s.Save(ctx, owner, &p); err != nil {
		t.Fatal(err)
	}
	if _, err := s.IconURL(ctx, member, p.ID); !errors.Is(err, tenant.ErrForbidden) {
		t.Fatal(err)
	}
	if err := s.Save(ctx, member, &p); !errors.Is(err, tenant.ErrForbidden) {
		t.Fatal(err)
	}
	if err := s.Save(ctx, owner, &p); !errors.Is(err, ErrInput) {
		t.Fatal("creation ticket reused on existing project", err)
	}
	list, err := s.List(ctx, owner)
	if err != nil || len(list) != 1 || !list[0].HasIcon || list[0].IconStorageID != nil {
		t.Fatal("list", err)
	}
	p = list[0]
	p.Description = "只改简介"
	if err := s.Save(ctx, owner, &p); err != nil {
		t.Fatal(err)
	}
	address, err := s.IconURL(ctx, owner, p.ID)
	if err != nil || !strings.HasPrefix(address, srv.URL+"/v2/read/") {
		t.Fatal("preview", err)
	}
	p.Version++
	p.IconStorageID = new(int64)
	if err := s.Save(ctx, owner, &p); err != nil {
		t.Fatal(err)
	}
	if _, err := s.IconURL(ctx, owner, p.ID); !errors.Is(err, tenant.ErrNotFound) {
		t.Fatal(err)
	}
	n := Node{Kind: "image", Name: "a.png", Ticket: "wrong", FileID: f.ID}
	if err := s.SaveNode(ctx, owner, p.ID, &n); !errors.Is(err, ErrInput) {
		t.Fatal(err)
	}
	image := bind(&p, false)
	n.FileID, n.Ticket = image.ID, p.IconTicket
	if err := s.SaveNode(ctx, owner, p.ID, &n); err != nil {
		t.Fatal(err)
	}
	preview, err := s.Preview(ctx, owner, p.ID, n.ID)
	if err != nil || preview.Image != nil || !strings.HasPrefix(preview.ImageURL, srv.URL+"/v2/read/") {
		t.Fatal("direct node access", err)
	}
	if preview.FetchURL != srv.URL+"/"+target.Load().(string) {
		t.Fatal("missing direct URL on node detail")
	}
	if _, err := s.Preview(ctx, member, p.ID, n.ID); !errors.Is(err, tenant.ErrForbidden) {
		t.Fatal(err)
	}
}
