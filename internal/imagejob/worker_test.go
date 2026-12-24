package imagejob

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql/driver"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/aicredit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"github.com/DATA-DOG/go-sqlmock"
)

type memoryFiles struct{ saved int }

func (*memoryFiles) Origin() string { return "storage" }
func (f *memoryFiles) Save(_ context.Context, _ int64, _ []byte, format string) (string, error) {
	f.saved++
	return "objects/one." + format, nil
}

func mockService(t *testing.T) (*Service, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Error(err)
		}
		_ = db.Close()
	})
	ids := idgen.New(cache.NewLocal(), 1, 1)
	return &Service{DB: db, IDs: ids, Binding: func(context.Context, int64, string) (string, error) { return "binding", nil }, Credits: aicredit.NewService(aicredit.NewRepository(db, ids), nil)}, mock
}

type storedImage struct{}

func (storedImage) Match(value driver.Value) bool {
	data, ok := value.([]byte)
	var out outcome
	return ok && json.Unmarshal(data, &out) == nil && out.File != nil && out.File.ID == "objects/one.png" &&
		!out.UsageReported && out.Finish.Disposition == aicredit.ImageCharge && out.Finish.Usage.OutputImages == 1 &&
		!bytes.Contains(data, []byte("b64_json"))
}

func TestWorkerDeliversOneImageWhenUsageMissing(t *testing.T) {
	s, mock := mockService(t)
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 3, 2))); err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/images/generations" {
			t.Error("unexpected image request")
		}
		_, _ = fmt.Fprintf(w, `{"data":[{"b64_json":"%s"}]}`, base64.StdEncoding.EncodeToString(img.Bytes()))
	}))
	defer api.Close()
	box, err := secretbox.New(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	key, err := box.Seal("image-test")
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("image-test"))
	s.Models = oaedit.NewModelRepository(s.DB, s.IDs, box, api.URL, nil, "")
	files := &memoryFiles{}
	s.Storage = func(context.Context) (Storage, error) { return files, nil }
	model := oaedit.SelectedImageModel{ProviderID: 9, BaseURL: api.URL, Adapter: "openai", Model: "img", Meter: oaedit.ImageCount, Spec: oaedit.ImageSpec{Width: 3, Height: 2}}
	j := job{ID: 1, Revision: 3, State: "queued", Snapshot: snapshot{Origin: "storage", Binding: "binding", Model: model, Digest: digest[:], Operation: "generate_image", Deadline: time.Now().Add(time.Minute)}}
	mock.ExpectQuery("SELECT base_url,key_enc").WithArgs(9).WillReturnRows(sqlmock.NewRows([]string{"base_url", "key_enc"}).AddRow(api.URL, key))
	mock.ExpectExec("INSERT INTO oa_ai_model_access").WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectExec("UPDATE image_job SET state='settling'.*WHERE id=.+ AND revision=").WithArgs(storedImage{}, "", 1, 3).WillReturnResult(sqlmock.NewResult(0, 1))
	anyArg := sqlmock.AnyArg()
	mock.ExpectExec("UPDATE oa_ai_usage").WithArgs(anyArg, "", "unknown", nil, anyArg, anyArg, anyArg, anyArg, anyArg, 0, 1, nil, 0).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE image_job SET state=.*AND state='settling'").WithArgs("succeeded", 1, 4).WillReturnResult(sqlmock.NewResult(0, 1))
	if err := s.advance(t.Context(), j); err != nil || files.saved != 1 {
		t.Fatalf("err=%v, writes=%d", err, files.saved)
	}
}

func TestExpiredWorkerCannotSettle(t *testing.T) {
	s, mock := mockService(t)
	mock.ExpectExec("UPDATE image_job SET state='settling'.*WHERE id=.+ AND revision=").WithArgs(sqlmock.AnyArg(), "", 12, 7).WillReturnResult(sqlmock.NewResult(0, 0))
	if err := s.advance(t.Context(), job{ID: 12, Revision: 7, State: "submitting"}); err != nil {
		t.Fatal(err)
	}
}
func TestTemporaryLookupFailureOnlyRetriesQuery(t *testing.T) {
	s, mock := mockService(t)
	s.Binding = func(context.Context, int64, string) (string, error) { return "", errors.New("db unavailable") }
	mock.ExpectExec("UPDATE image_job SET state='submitted'").WithArgs("original", 12, 7).WillReturnResult(sqlmock.NewResult(0, 1))
	if err := s.advance(t.Context(), job{ID: 12, Revision: 7, TaskID: "original", State: "submitted", Snapshot: snapshot{Deadline: time.Now().Add(time.Minute)}}); err != nil {
		t.Fatal(err)
	}
}
func TestRetryIsScopedAndNeverGeneratesAgain(t *testing.T) {
	s, mock := mockService(t)
	in := Input{WorkspaceID: 20, ActorID: 7, AppID: "wx", Purpose: "body", Prompt: "first", RequestID: "01234567-89ab-cdef-0123-456789abcdef", Points: new(int64), QuoteID: "prior"}
	fp := in.fingerprint()
	for _, tc := range []struct {
		binding, prompt string
		err             error
	}{
		{"binding", "first", nil}, {"binding", "second", aicredit.ErrDuplicate}, {"old", "first", aicredit.ErrNotFound},
	} {
		in.Prompt = tc.prompt
		raw, _ := json.Marshal(snapshot{Binding: tc.binding})
		rows := sqlmock.NewRows(strings.Split("id tenant actor app request fp credit state snapshot upstream result version", " ")).AddRow(19, 20, 7, "wx", in.RequestID, fp, 0, "submitted", raw, "upstream", nil, 3)
		mock.ExpectQuery("FROM image_job WHERE tenant_id=.+ AND actor_id=.+ AND appid=.+ AND request_key=").WithArgs(20, 7, "wx", in.RequestID).WillReturnRows(rows)
		var got Status
		var err error
		if tc.binding == "old" {
			got, err = s.Query(t.Context(), in)
		} else {
			got, err = s.Start(t.Context(), in)
		}
		if !errors.Is(err, tc.err) || err == nil && got.ID != 19 {
			t.Fatalf("state %+v, err %v", got, err)
		}
	}
}
