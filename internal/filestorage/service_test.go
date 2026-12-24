package filestorage

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
)

func TestConfirmChecksActualGFSObjectAndTicket(t *testing.T) {
	r, m := mockRepo(t)
	var object string
	var width = 100
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case strings.HasPrefix(req.URL.Path, "/v2/read/url/"):
			_, _ = fmt.Fprintf(w, `{"code":0,"data":{"val":"https://bucket.oss-cn-hangzhou.aliyuncs.com/%s"}}`, object)
		case req.URL.Path == "/alioss/objects/42/metadata":
			_, _ = fmt.Fprintf(w, `{"code":0,"data":{"fileId":42,"fileSize":10,"contentType":"image/jpeg","imageMetadata":{"format":"JPG","imageWidth":"%d","imageHeight":"100"}}}`, width)
		default:
			t.Errorf("unexpected request %s", req.URL.Path)
		}
	}))
	defer srv.Close()
	c := Config{Provider: "gfs", URL: srv.URL, AppID: "demo", Secret: "secret"}
	s, err := r.service(c, false)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	scope := Scope{Owner: "1", Dir: "wxcp-draft-assets/1", MaxBytes: 20, Formats: []string{"jpeg"}}
	f, err := s.Prepare(ctx, scope, Request{Name: "1.jpg", ContentType: "image/jpeg", Size: 10})
	if err != nil {
		t.Fatal(err)
	}
	rec := Receipt{Ticket: f.Ticket, Key: "42"}
	reject := func(scope Scope) {
		t.Helper()
		if _, err := s.Confirm(ctx, scope, rec); !errors.Is(err, ErrInvalid) {
			t.Fatalf("not rejected: %v", err)
		}
	}
	object = "wxcp-draft-assets/2/a.jpg"
	reject(scope)
	raw, _ := base64.StdEncoding.DecodeString(f.Fields["policy"])
	var policy struct{ SavePath string }
	if err = json.Unmarshal(raw, &policy); err != nil {
		t.Fatal(err)
	}
	object = strings.ReplaceAll(policy.SavePath, "{{uuid}}", "uuid")
	other := scope
	other.Owner = "2"
	reject(other)
	s.test = true
	reject(scope)
	s.test = false
	width = 1_000_000
	reject(scope)
	width = 100
	m.ExpectQuery("SELECT id").WillReturnRows(sqlmock.NewRows([]string{"id"}))
	m.ExpectExec("INSERT INTO storage_file").WillReturnResult(sqlmock.NewResult(0, 1))
	for range 2 {
		file, err := s.Confirm(ctx, scope, rec)
		if err != nil || file.ID != 1 || !s.Bound(ctx, scope, f.Ticket, file.ID) || s.Bound(ctx, other, f.Ticket, file.ID) {
			t.Fatalf("confirm: %+v %v", file, err)
		}
	}
	rec.Key = "43"
	reject(scope)
	m.ExpectQuery("SELECT provider, storage_origin").WillReturnRows(sqlmock.NewRows([]string{"provider", "storage_origin", "file_key"}).AddRow("gfs", "other", "42"))
	if _, err = s.URL(ctx, 1, scope.Dir, Preview); !errors.Is(err, ErrOrigin) {
		t.Fatalf("misrouted file: %v", err)
	}
}

func TestReadUsesFinalURLAndRejectsWrongDir(t *testing.T) {
	var base string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v2/read/url/"):
			_, _ = fmt.Fprintf(w, `{"code":0,"data":{"val":"%s/wxcp-projects/5/test.jpg"}}`, base)
		case r.URL.Path == "/wxcp-projects/5/test.jpg":
			_, _ = fmt.Fprint(w, "image")
		default:
			t.Errorf("unexpected server-side request path %q", r.URL.Path)
		}
	}))
	defer srv.Close()
	base = srv.URL
	r, m := mockRepo(t)
	s, err := r.service(Config{Provider: "gfs", URL: base, AppID: "demo", Secret: "secret"}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"wxcp-projects/5", "wxcp-projects/6"} {
		m.ExpectQuery("SELECT provider, storage_origin").WillReturnRows(sqlmock.NewRows([]string{"provider", "storage_origin", "file_key"}).AddRow("gfs", s.Origin(), "42"))
		b, err := s.Read(t.Context(), 1, dir, 100)
		if dir == "wxcp-projects/5" && (err != nil || string(b) != "image") || dir == "wxcp-projects/6" && err == nil {
			t.Fatalf("read %s = %q, %v", dir, b, err)
		}
	}
}

func TestImageValidationReliesOnActualFormatAndDimensions(t *testing.T) {
	req := Request{Name: "a.jpg", ContentType: "image/jpeg", Size: 1024}
	for _, tc := range []struct {
		mime, format string
		size         int64
		w, h         json.Number
		valid        bool
	}{
		{"image/jpeg", "jpg", 1024, "4000", "10000", true},
		{"image/jpeg", "JPEG", 1024, "1", "1", true},
		{"image/jpeg", "png", 1024, "100", "200", false},
		{"image/png", "jpg", 1024, "100", "200", false},
		{"image/jpeg", "jpg", 2048, "100", "200", false},
		{"image/jpeg", "jpg", 1024, "4001", "10000", false},
		{"image/jpeg", "jpg", 1024, "", "100", false},
	} {
		if (verifyImage(req, tc.size, tc.mime, tc.format, tc.w, tc.h) == nil) != tc.valid {
			t.Errorf("metadata accepted incorrectly: %+v", tc)
		}
	}
}

func TestPrepareRejectsUnusableTicketAndWrongScope(t *testing.T) {
	r, _ := mockRepo(t)
	s, err := r.Test(t.Context(), Config{Provider: "gfs", URL: "https://files.example.com", AppID: "demo", Secret: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	scope := Scope{Owner: "user", Dir: "site-icons", MaxBytes: 512, Formats: []string{"png"}}
	for _, req := range []Request{
		{Name: "a.png", ContentType: "image/png", Size: 513},
		{Name: "a.png", ContentType: "image/jpeg", Size: 512},
		{Name: "a.png", ContentType: "image/png", Size: 0},
	} {
		if _, err = s.Prepare(t.Context(), scope, req); !errors.Is(err, ErrInvalid) {
			t.Fatalf("unexpected result: %v", err)
		}
	}
	if _, err = s.Confirm(t.Context(), scope, Receipt{Ticket: "expired", Key: "42"}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
}

// Align two callers at the same ticket transition, without timing sleeps.
type racingCache struct {
	cache.Cache
	ready sync.WaitGroup
}

func (c *racingCache) CompareAndSwap(ctx context.Context, key, old, next string) (bool, error) {
	c.ready.Done()
	c.ready.Wait()
	return c.Cache.CompareAndSwap(ctx, key, old, next)
}

func TestConcurrentConfirm(t *testing.T) {
	for _, phase := range []string{"pin", "register", "different keys"} {
		t.Run(phase, func(t *testing.T) {
			r, m := mockRepo(t)
			ctx := t.Context()
			mc := &racingCache{Cache: r.mc}
			mc.ready.Add(2)
			r.mc = mc
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if strings.HasPrefix(req.URL.Path, "/v2/read/url/") {
					_, _ = fmt.Fprint(w, `{"code":0,"data":{"val":"https://oss.example.com/site/ticket-uuid.png"}}`)
				} else {
					id := strings.Split(req.URL.Path, "/")[3]
					_, _ = fmt.Fprintf(w, `{"code":0,"data":{"fileId":%s,"fileSize":8,"contentType":"image/png","imageMetadata":{"format":"png","imageWidth":"2","imageHeight":"1"}}}`, id)
				}
			}))
			defer srv.Close()
			svc, err := r.service(Config{Provider: "gfs", URL: srv.URL, AppID: "demo", Secret: "secret"}, phase != "register")
			if err != nil {
				t.Fatal(err)
			}
			scope := Scope{Owner: "user", Dir: "site", MaxBytes: 8, Formats: []string{"png"}}
			u := upload{Owner: scope.Owner, Dir: scope.Dir, Origin: svc.Origin(), Target: "site/ticket.png", Test: svc.test, Request: Request{Name: "a.png", ContentType: "image/png", Size: 8}}
			if phase == "register" {
				u.Key = "42"
				for range 2 {
					m.ExpectQuery("SELECT id").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(55))
				}
			}
			raw, _ := json.Marshal(u)
			if err = mc.Set(ctx, ticketKey("ticket"), string(raw), ticketTTL); err != nil {
				t.Fatal(err)
			}
			keys := []string{"42", "42"}
			if phase == "different keys" {
				keys[1] = "43"
			}
			results := make(chan error, 2)
			for _, key := range keys {
				go func() {
					f, e := svc.Confirm(ctx, scope, Receipt{Ticket: "ticket", Key: key})
					if e == nil && phase == "register" && f.ID != 55 {
						e = fmt.Errorf("wrong ID %d", f.ID)
					}
					results <- e
				}()
			}
			rejected := 0
			for range 2 {
				if e := <-results; e != nil {
					if !errors.Is(e, ErrInvalid) {
						t.Fatal(e)
					}
					rejected++
				}
			}
			if phase == "different keys" && rejected != 1 || phase != "different keys" && rejected != 0 {
				t.Fatalf("unexpected rejections: %d", rejected)
			}
		})
	}
}

func TestFetchURLUsesCheckedPublicObject(t *testing.T) {
	target := "https://files.example/wxcp-projects/5/a.jpg?signature=signed"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/v2/read/url/") {
			t.Errorf("unexpected request %s", r.URL.Path)
		}
		_, _ = fmt.Fprintf(w, `{"code":0,"data":{"val":%q}}`, target)
	}))
	defer srv.Close()
	r, m := mockRepo(t)
	s, err := r.service(Config{Provider: "gfs", URL: srv.URL, AppID: "demo", Secret: "secret"}, false)
	if err != nil {
		t.Fatal(err)
	}
	lookup := func(dir string, use ReadUse) (string, error) {
		m.ExpectQuery("SELECT provider, storage_origin").WithArgs(10).WillReturnRows(sqlmock.NewRows([]string{"provider", "storage_origin", "file_key"}).AddRow("gfs", s.Origin(), "42"))
		return s.URL(t.Context(), 10, dir, use)
	}
	if addr, err := lookup("wxcp-projects/5", Fetch); err != nil || addr != target {
		t.Fatalf("direct URL missing: %v", err)
	}
	if addr, err := lookup("wxcp-projects/5", Preview); err != nil || !strings.HasPrefix(addr, srv.URL+"/v2/read/") {
		t.Fatalf("ordinary preview changed: %v", err)
	}
	if _, err := lookup("wxcp-projects/6", Fetch); !errors.Is(err, ErrInvalid) {
		t.Fatal("wrong directory accepted", err)
	}
	target = "https://demo.oss-cn-hangzhou-internal.aliyuncs.com/wxcp-projects/5/a.jpg"
	if _, err := lookup("wxcp-projects/5", Fetch); err == nil {
		t.Fatal("intranet address returned to browser")
	}
}
