//go:build integration

package project

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/gfs"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
)

func TestProjectIcon(t *testing.T) {
	s, owner, member := fixture(t)
	ctx := t.Context()
	var first, second bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 4, 3))
	if err := png.Encode(&first, img); err != nil {
		t.Fatal(err)
	}
	if err := jpeg.Encode(&second, img, nil); err != nil {
		t.Fatal(err)
	}
	var uploads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/upload":
			f, _, err := r.FormFile("file")
			if err != nil {
				t.Error(err)
				return
			}
			raw, err := io.ReadAll(f)
			_ = f.Close()
			if err != nil {
				t.Error(err)
				return
			}
			id := uploads.Add(1)
			if !bytes.Equal(raw, [][]byte{first.Bytes(), second.Bytes()}[id-1]) {
				t.Error("wrong image")
			}
			_, _ = fmt.Fprintf(w, `{"code":0,"data":{"val":%d}}`, id)
		case strings.HasPrefix(r.URL.Path, "/read/url/"):
			_, _ = fmt.Fprintf(w, `{"code":0,"data":{"val":%q}}`, "http://"+r.Host+"/object")
		case r.URL.Path == "/object":
			_, _ = w.Write([][]byte{first.Bytes(), second.Bytes()}[uploads.Load()-1])
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	s.GFS = func(context.Context) (*gfs.Client, error) {
		return gfs.New(gfs.Config{URL: srv.URL, AppID: "test", AppSecret: "test", PublicReadSecret: "test"})
	}
	p := Project{Name: "产品", IconImage: first.Bytes()}
	if err := s.Save(ctx, owner, &p); err != nil {
		t.Fatal(err)
	}
	check := func(expected []byte) {
		t.Helper()
		list, err := s.List(ctx, owner)
		if err != nil || len(list) != 1 || list[0].HasIcon != (expected != nil) || list[0].IconImage != nil {
			t.Fatalf("list=%v err=%v", list, err)
		}
		p = list[0]
		data, err := s.ReadIcon(ctx, owner, p.ID)
		if expected == nil {
			if !errors.Is(err, tenant.ErrNotFound) {
				t.Fatal(err)
			}
		} else if err != nil || !bytes.Equal(data, expected) {
			t.Fatal("incorrect icon", err)
		}
	}
	check(first.Bytes())
	if _, err := s.ReadIcon(ctx, member, p.ID); !errors.Is(err, tenant.ErrForbidden) {
		t.Fatal("unassigned read", err)
	}
	p.Description = "只改简介"
	if err := s.Save(ctx, owner, &p); err != nil {
		t.Fatal(err)
	}
	check(first.Bytes())
	p.IconImage = second.Bytes()
	if err := s.Save(ctx, member, &p); !errors.Is(err, tenant.ErrForbidden) {
		t.Fatal("unassigned write", err)
	}
	if err := s.Save(ctx, owner, &p); err != nil {
		t.Fatal(err)
	}
	check(second.Bytes())
	p.IconImage = []byte{}
	if err := s.Save(ctx, owner, &p); err != nil {
		t.Fatal(err)
	}
	check(nil)
	if uploads.Load() != 2 {
		t.Fatal("unexpected upload count")
	}
}
