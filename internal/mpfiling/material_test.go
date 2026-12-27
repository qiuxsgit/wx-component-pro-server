//go:build integration

package mpfiling_test

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/filestorage"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpfiling"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func TestDeleteMaterial(t *testing.T) {
	db, r, s := filingDB(t)
	ctx := t.Context()
	var removed, ready atomic.Bool
	var object atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		switch {
		case strings.HasPrefix(q.URL.Path, "/v2/read/url/"):
			policy, _ := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(q.URL.Path, "/v2/read/url/"))
			net := ""
			if strings.Contains(string(policy), "internalFlag") {
				net = "-internal"
			}
			_, _ = fmt.Fprintf(w, `{"code":0,"data":{"val":"https://demo.oss-cn-hangzhou%s.aliyuncs.com/%s"}}`, net, object.Load())
		case q.URL.Path == "/alioss/objects/42/metadata":
			if removed.Load() {
				_, _ = fmt.Fprint(w, `{"code":10007}`)
				return
			}
			_, _ = fmt.Fprint(w, `{"code":0,"data":{"fileId":42,"fileSize":10,"contentType":"image/png","imageMetadata":{"format":"PNG","imageWidth":1,"imageHeight":2}}}`)
		case q.URL.Path == "/alioss/sdk/objects/delete":
			if !ready.Load() {
				_, _ = fmt.Fprint(w, `{"code":30020}`)
				return
			}
			removed.Store(true)
			_, _ = fmt.Fprint(w, `{"code":0}`)
		default:
			t.Error("unexpected request")
		}
	}))
	defer srv.Close()
	lib := mpfiling.NewMaterialLibrary(r, testdb.FileStorage(t, db, srv.URL))
	d, err := r.SaveDraft(ctx, s, mpfiling.DraftInput{Kind: "combined", Step: 1})
	if err != nil {
		t.Fatal(err)
	}
	in := mpfiling.MaterialInput{ID: d.ID, Revision: d.Revision, Slot: "license", Request: filestorage.Request{Name: "license.png", ContentType: "image/png", Size: 10}}
	manager := s
	manager.View = false
	form, err := lib.PrepareMaterial(ctx, manager, in)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := base64.StdEncoding.DecodeString(form.Fields["policy"])
	var policy struct{ SavePath string }
	if err = json.Unmarshal(raw, &policy); err != nil {
		t.Fatal(err)
	}
	object.Store(strings.ReplaceAll(policy.SavePath, "{{uuid}}", "test"))
	in.Receipt = filestorage.Receipt{Ticket: form.Ticket, Key: "42"}
	wrong := in
	wrong.Slot = "subject_front"
	if _, err = lib.BindMaterial(ctx, manager, wrong); err == nil {
		t.Fatal("wrong slot accepted")
	}
	uploaded, err := lib.BindMaterial(ctx, manager, in)
	if err != nil || !uploaded.Bound || uploaded.Revision != 2 || uploaded.URL != "" {
		t.Fatal("manager upload", err)
	}
	if _, err = lib.BindMaterial(ctx, manager, in); err != nil {
		t.Fatal("retry binding", err)
	}
	d, err = r.GetDraft(ctx, s)
	if err != nil || d.Revision != 2 || d.Refs["license"] == "" {
		t.Fatal("binding replay", err)
	}
	id, _ := strconv.ParseInt(d.Refs["license"], 10, 64)
	var storedName string
	if err = db.QueryRow("SELECT f.file_name FROM storage_file f JOIN mp_filing_material m ON m.file_id=f.id WHERE m.id=?", id).Scan(&storedName); err != nil || storedName != "" {
		t.Error("raw name copied to storage_file", err)
	}
	if _, _, err = lib.ReadMaterial(ctx, s, 1, "license"); !errors.Is(err, mpfiling.ErrConflict) {
		t.Fatal("read without reservation", err)
	}
	library := s
	library.AppID = ""
	if _, err = lib.GetMaterial(ctx, manager, id); !errors.Is(err, mpfiling.ErrScope) {
		t.Fatal("manager preview", err)
	}
	foreign := library
	foreign.TenantID++
	if _, err = lib.GetMaterial(ctx, foreign, id); err == nil {
		t.Fatal("foreign preview")
	}
	m, err := lib.GetMaterial(ctx, library, id)
	if err != nil || !strings.HasPrefix(m.URL, srv.URL+"/v2/read/") || len(m.Applications) != 1 {
		t.Fatal("preview/impact", err)
	}
	unavailable := mpfiling.NewMaterialLibrary(r, func(context.Context) (*filestorage.Service, error) {
		return nil, errors.New("offline")
	})
	if _, err = unavailable.GetMaterial(ctx, library, id); err == nil {
		t.Fatal("preview still available")
	}
	impact, err := unavailable.MaterialImpact(ctx, library, id)
	if err != nil || impact.URL != "" || len(impact.Applications) != 1 {
		t.Fatal("impact requires storage", err)
	}
	platform := library
	platform.Platform = true
	if err = lib.DeleteMaterial(ctx, platform, id); !errors.Is(err, mpfiling.ErrScope) {
		t.Fatal("platform delete", err)
	}
	if err = unavailable.DeleteMaterial(ctx, library, id); !errors.Is(err, mpfiling.ErrCleanup) {
		t.Fatal("failed delete", err)
	}
	if _, err = r.SaveDraft(ctx, s, mpfiling.DraftInput{ID: d.ID, Revision: d.Revision, Kind: d.Kind, Step: 1}); !errors.Is(err, mpfiling.ErrConflict) {
		t.Fatal("stale save", err)
	}
	next, err := r.GetDraft(ctx, s)
	if err != nil || len(next.Refs) != 0 {
		t.Fatal("dangling reference", err)
	}
	items, total, err := lib.ListMaterials(ctx, library, mpfiling.MaterialFilter{})
	if err != nil || total != 1 || items[0].State != "deleting" || items[0].URL != "" {
		t.Fatal("cleanup status", err)
	}
	if err = lib.DeleteMaterial(ctx, library, id); !errors.Is(err, mpfiling.ErrCleanup) {
		t.Fatal("storage failed to remove", err)
	}
	ready.Store(true)
	if err = lib.DeleteMaterial(ctx, library, id); err != nil || !removed.Load() {
		t.Fatal("retry cleanup", err)
	}
	if _, err = lib.BindMaterial(ctx, manager, in); !errors.Is(err, mpfiling.ErrMaterial) {
		t.Fatal("replay resurrected", err)
	}
	if _, total, err = lib.ListMaterials(ctx, library, mpfiling.MaterialFilter{}); err != nil || total != 0 {
		t.Fatal("deleted still visible", err)
	}
}

func TestSendDeleteRace(t *testing.T) {
	for _, order := range []string{"send", "delete", "concurrent"} {
		t.Run(order, func(t *testing.T) {
			db, r, s := filingDB(t)
			other, err := sql.Open("mysql", os.Getenv(testdb.DSNEnv))
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			box, err := secretbox.New(strings.Repeat("ab", 32))
			if err != nil {
				t.Fatal(err)
			}
			lib := mpfiling.NewMaterialLibrary(mpfiling.NewRepository(other, testdb.IDGen(t, db, "mp_filing_material"), box), nil)
			ctx := t.Context()
			workspace := s
			workspace.AppID = ""
			in := mpfiling.MaterialInput{Slot: "contact"}
			in.Form.AuthData.ContactInfo = wxopen.AuthContact{Name: "张三", Mobile: "13800000001", Email: "test@example.org"}
			m, err := lib.AddMaterial(ctx, workspace, in)
			if err != nil {
				t.Fatal(err)
			}
			items, total, err := lib.ListMaterials(ctx, workspace, mpfiling.MaterialFilter{Category: "person", Query: "张"})
			if err != nil || total != 1 || items[0].Name != "张三" || items[0].Form != nil {
				t.Fatal("search", err)
			}
			d, err := r.SaveDraft(ctx, s, mpfiling.DraftInput{Kind: "auth", Step: 2, Reuse: map[string]string{"contact": m.ID}})
			if err != nil {
				t.Fatal(err)
			}
			did, _ := strconv.ParseInt(d.ID, 10, 64)
			mid, _ := strconv.ParseInt(m.ID, 10, 64)
			send, del := make(chan error, 1), make(chan error, 1)
			startSend, startDel := make(chan struct{}), make(chan struct{})
			go func() { <-startSend; send <- r.BeginSubmit(ctx, s, did, d.Revision) }()
			go func() { <-startDel; del <- lib.DeleteMaterial(ctx, workspace, mid) }()
			if order == "delete" {
				close(startDel)
				if err = <-del; err != nil {
					t.Fatal(err)
				}
				del <- nil
				close(startSend)
			} else {
				close(startSend)
				if order == "send" {
					if err = <-send; err != nil {
						t.Fatal(err)
					}
					send <- nil
				}
				close(startDel)
			}
			se, de := <-send, <-del
			if (se == nil) == (de == nil) || se != nil && !errors.Is(se, mpfiling.ErrConflict) || de != nil && !errors.Is(de, mpfiling.ErrSending) {
				t.Fatalf("send=%v delete=%v", se, de)
			}
			if de == nil {
				got, err := r.GetDraft(ctx, s)
				if err != nil || got.Form.AuthData.ContactInfo.Name != "" {
					t.Fatal("retained profile", err)
				}
			}
		})
	}
}

func TestMaterialSlotReuse(t *testing.T) {
	db, r, s := filingDB(t)
	ctx := t.Context()
	for _, tc := range []struct {
		purpose string
		bad     []string
		valid   string
	}{
		{"license", []string{"license:0", "license:a", "license:0:0"}, "license"},
		{"qualification_other", []string{"qualification_other", "qualification_other:00", "qualification_other:10", "qualification_other:-1"}, "qualification_other:0"},
	} {
		testdb.Exec(t, db, `INSERT INTO mp_filing_material(id,tenant_id,category,purpose,file_id) VALUES (987654,?,'file',?,123)`, s.TenantID, tc.purpose)
		in := mpfiling.DraftInput{Kind: "auth", Step: 1}
		for _, slot := range tc.bad {
			in.Reuse = map[string]string{slot: "987654"}
			if _, err := r.SaveDraft(ctx, s, in); !errors.Is(err, mpfiling.ErrMaterial) {
				t.Fatalf("accepted alias %q: %v", slot, err)
			}
		}
		in.Reuse = map[string]string{tc.valid: "987654"}
		d, err := r.SaveDraft(ctx, s, in)
		if err != nil || d.Refs[tc.valid] != "987654" {
			t.Fatal("valid slot", err)
		}
		id, _ := strconv.ParseInt(d.ID, 10, 64)
		if err = r.DeleteDraft(ctx, s, id, d.Revision); err != nil {
			t.Fatal(err)
		}
		testdb.Exec(t, db, "DELETE FROM mp_filing_material WHERE tenant_id=?", s.TenantID)
	}
}

func TestMaterialSharedReservation(t *testing.T) {
	db, r, s := filingDB(t)
	ctx := t.Context()
	lib := mpfiling.NewMaterialLibrary(r, nil)
	workspace := s
	workspace.AppID = ""
	in := mpfiling.MaterialInput{Slot: "contact"}
	in.Form.AuthData.ContactInfo = wxopen.AuthContact{Name: "甲", Mobile: "13800000001", Email: "test@example.org"}
	m, err := lib.AddMaterial(ctx, workspace, in)
	if err != nil {
		t.Fatal(err)
	}
	mid, _ := strconv.ParseInt(m.ID, 10, 64)
	second := s
	second.AppID = "filing_second"
	testdb.Exec(t, db, "INSERT INTO authorizer(id,appid,account_type,tenant_id,tenant_bound_at,func_ids,created_at,updated_at) VALUES (?,?,2,?,NOW(6),'[18]',NOW(6),NOW(6))", s.TenantID-1, second.AppID, s.TenantID)
	t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM authorizer WHERE appid=?", second.AppID) })
	t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM mp_filing_application WHERE appid=?", second.AppID) })
	second, err = r.ScopeFor(ctx, second)
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []mpfiling.Scope{s, second} {
		d, err := r.SaveDraft(ctx, target, mpfiling.DraftInput{Kind: "auth", Step: 2, Reuse: map[string]string{"contact": m.ID}})
		if err != nil {
			t.Fatal(err)
		}
		did, _ := strconv.ParseInt(d.ID, 10, 64)
		if err = r.BeginSubmit(ctx, target, did, d.Revision); err != nil {
			t.Fatal(err)
		}
	}
	testdb.Exec(t, db, "UPDATE mp_filing_application SET sending=0 WHERE appid=?", s.AppID)
	if err = lib.DeleteMaterial(ctx, workspace, mid); !errors.Is(err, mpfiling.ErrSending) {
		t.Fatal("second reservation ignored", err)
	}
	got, err := lib.GetMaterial(ctx, workspace, mid)
	if err != nil || len(got.Applications) != 2 || got.Form == nil || got.Form.AuthData.ContactInfo.Mobile != "****0001" {
		t.Fatal("rollback or masking", err)
	}
	testdb.Exec(t, db, "UPDATE mp_filing_application SET sending=0 WHERE appid=?", second.AppID)
	if err = lib.DeleteMaterial(ctx, workspace, mid); err != nil {
		t.Fatal(err)
	}
	for _, target := range []mpfiling.Scope{s, second} {
		d, err := r.GetDraft(ctx, target)
		if err != nil || len(d.Refs) > 0 || d.Form.AuthData.ContactInfo.Name != "" {
			t.Fatal("stale sensitive data", err)
		}
	}
}

type mockOSS func(*http.Request) (*http.Response, error)

func (f mockOSS) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDeleteMaterialOSSExpiry(t *testing.T) {
	db, r, s := filingDB(t)
	ctx := t.Context()
	// 复用测试库现有的存储配置备份及恢复。
	testdb.FileStorage(t, db, "http://127.0.0.1")
	box, err := secretbox.New(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	files := filestorage.New(db, box, testdb.IDGen(t, db, "storage_file"), nil)
	config := filestorage.Config{Provider: "oss", Bucket: "filing-test", Region: "cn-shanghai", Secret: "fixture", AccessKeyID: "test", Internal: true}
	if err = files.SaveConfig(ctx, config); err != nil {
		t.Fatal(err)
	}
	lib := mpfiling.NewMaterialLibrary(r, files.Storage)
	key := fmt.Sprintf("wxcp/wxcp-mp-filing/%d/license/demo.png", s.TenantID)
	testdb.Exec(t, db, `INSERT INTO storage_file(id,provider,storage_origin,file_key,created_at) VALUES (?,'oss',?,?,NOW(6))`, s.TenantID, config.Origin(), key)
	t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM storage_file WHERE id=?", s.TenantID) })
	testdb.Exec(t, db, `INSERT INTO mp_filing_material(id,tenant_id,category,purpose,file_id) VALUES(987654,?,'file','license',?)`, s.TenantID, s.TenantID)
	d, err := r.SaveDraft(ctx, s, mpfiling.DraftInput{Kind: "auth", Step: 1, Reuse: map[string]string{"license": "987654"}})
	if err != nil {
		t.Fatal(err)
	}
	transport := http.DefaultTransport
	defer func() { http.DefaultTransport = transport }()
	deleted := false
	http.DefaultTransport = mockOSS(func(req *http.Request) (*http.Response, error) {
		res := &http.Response{Header: make(http.Header), Body: http.NoBody, Request: req}
		switch req.Method {
		case "DELETE":
			deleted = true
			res.StatusCode = http.StatusNoContent
		case "HEAD":
			res.StatusCode = http.StatusNotFound
		default:
			t.Error("unexpected OSS request")
		}
		return res, nil
	})
	workspace := s
	workspace.AppID = ""
	if err = lib.DeleteMaterial(ctx, workspace, 987654); !errors.Is(err, mpfiling.ErrCleanupDeferred) || !errors.Is(err, mpfiling.ErrCleanup) || !strings.Contains(err.Error(), "一分钟") || deleted {
		t.Fatal("cleaned before form expiry", err)
	}
	m, err := lib.GetMaterial(ctx, workspace, 987654)
	if err != nil || m.State != "deleting" || m.URL != "" {
		t.Fatal("pending material exposed", err)
	}
	next, err := r.GetDraft(ctx, s)
	if err != nil || len(next.Refs) != 0 || next.Revision <= d.Revision {
		t.Fatal("still bound", err)
	}
	testdb.Exec(t, db, "UPDATE storage_file SET created_at=NOW(6)-INTERVAL 61 SECOND WHERE id=?", s.TenantID)
	if err = lib.DeleteMaterial(ctx, workspace, 987654); err != nil || !deleted {
		t.Fatal("expired cleanup", err)
	}
	if _, err = lib.GetMaterial(ctx, workspace, 987654); !errors.Is(err, mpfiling.ErrMaterial) {
		t.Fatal("cleanup incomplete", err)
	}
}

func TestDeleteMaterialLegalPerson(t *testing.T) {
	_, r, s := filingDB(t)
	ctx := t.Context()
	in := mpfiling.DraftInput{Kind: "combined", Step: 4}
	in.Form.ICPSubject.LegalPersonInfo = &wxopen.FilingLegalPerson{Name: "独立法人", CertificateNumber: "12345678"}
	in.Form.ICPSubject.PrincipalInfo.Name = "负责人"
	d, err := r.SaveDraft(ctx, s, in)
	if err != nil {
		t.Fatal(err)
	}
	id, err := strconv.ParseInt(d.Refs["legal_person"], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	lib := mpfiling.NewMaterialLibrary(r, nil)
	owner := s
	owner.AppID, owner.Ownership = "", ""
	if err = lib.DeleteMaterial(ctx, owner, id); err != nil {
		t.Fatal(err)
	}
	current, err := r.GetDraft(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	p := current.Form.ICPSubject.LegalPersonInfo
	if p == nil || *p != (wxopen.FilingLegalPerson{}) || current.Refs["legal_person"] != "" || current.Revision <= d.Revision {
		t.Fatal("legal person deletion did not leave a required blank profile")
	}
}
