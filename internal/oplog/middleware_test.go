package oplog_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/middleware"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
)

type writerFunc func(context.Context, oplog.Record) error

func (f writerFunc) Append(ctx context.Context, record oplog.Record) error { return f(ctx, record) }

func TestAuditWritesOnlyForMutationMethods(t *testing.T) {
	gin.SetMode(gin.TestMode)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, tc := range []struct {
		method string
		writes bool
	}{
		{http.MethodPost, true}, {http.MethodPut, true}, {http.MethodPatch, true}, {http.MethodDelete, true},
		{http.MethodGet, false}, {http.MethodHead, false}, {http.MethodOptions, false}, {http.MethodConnect, false},
	} {
		t.Run(tc.method, func(t *testing.T) {
			var records []oplog.Record
			writer := writerFunc(func(_ context.Context, r oplog.Record) error {
				records = append(records, r)
				return nil
			})
			router := gin.New()
			router.Handle(tc.method, "/", oplog.Middleware(writer, oplog.ActionTenantCreate, func(*gin.Context) (oplog.Actor, oplog.Target) {
				return oplog.Actor{Type: oplog.ActorTenant, ID: 17, Name: "138****0000"}, oplog.Target{}
			}, logger), func(c *gin.Context) { httpx.Created(c, "new tenant") })

			router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(tc.method, "/", nil))
			if tc.writes {
				if len(records) != 1 || records[0].Result != oplog.ResultSuccess || records[0].ErrorCode != 0 {
					t.Fatalf("records = %+v, want one successful record", records)
				}
			} else if len(records) != 0 {
				t.Fatalf("records = %+v, want none", records)
			}
		})
	}
}

func TestAuditPreservesFailureEnvelopeAndWritesExplicitSnapshot(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	var got oplog.Record
	writer := writerFunc(func(ctx context.Context, r oplog.Record) error {
		got = r
		if d, ok := ctx.Deadline(); !ok || time.Until(d) > 5*time.Second || ctx.Err() != nil {
			t.Fatalf("audit context: deadline %v (%v), err %v", d, ok, ctx.Err())
		}
		return errors.New("database unavailable")
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	actor := oplog.Actor{Type: oplog.ActorTenant, ID: 18, Name: "139****0001"}
	tenantID := int64(81)
	initialTenantID := int64(62)
	target := oplog.Target{TenantID: &tenantID, AppID: "wx_app"}
	detail := map[string]any{"name": "new name"}
	router := gin.New()
	router.Use(middleware.RequestID())
	router.POST("/", oplog.Middleware(writer, oplog.ActionTenantTransfer, func(*gin.Context) (oplog.Actor, oplog.Target) {
		return oplog.Actor{}, oplog.Target{TenantID: &initialTenantID}
	}, logger), func(c *gin.Context) {
		oplog.SetActor(c, actor)
		oplog.SetTarget(c, target)
		oplog.SetDetail(c, detail)
		cancel()
		httpx.ErrorS(c, httpx.SubTenantDisabled, "租户已停用")
	})
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", strings.NewReader(`{"password":"secret"}`))
	request.Header.Set(middleware.HeaderRequestID, "req-oplog")
	request.RemoteAddr = "192.0.2.10:1234"
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	if response.Code != http.StatusOK || response.Body.String() != `{"code":403,"subCode":40302,"message":"租户已停用","requestId":"req-oplog"}` {
		t.Fatalf("response = %d %s", response.Code, response.Body)
	}
	want := oplog.Record{Actor: actor, Target: target, Action: oplog.ActionTenantTransfer, Detail: detail,
		Result: oplog.ResultFailure, ErrorCode: httpx.SubTenantDisabled, RequestID: "req-oplog", IP: "192.0.2.10", CreatedAt: got.CreatedAt}
	if !reflect.DeepEqual(got, want) || got.CreatedAt.IsZero() {
		t.Fatalf("record = %+v, want %+v with a timestamp", got, want)
	}
	if log := logs.String(); !strings.Contains(log, "level=ERROR") || !strings.Contains(log, "database unavailable") || !strings.Contains(log, "req-oplog") {
		t.Fatalf("log = %s", log)
	}
}

func TestAuditSkipsUnknownActor(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	writer := writerFunc(func(context.Context, oplog.Record) error {
		t.Fatal("wrote audit for unknown actor")
		return nil
	})
	router.POST("/", oplog.Middleware(writer, oplog.ActionAccountPassword, func(*gin.Context) (oplog.Actor, oplog.Target) {
		return oplog.Actor{}, oplog.Target{}
	}, logger), func(c *gin.Context) { httpx.ErrorL(c, http.StatusUnauthorized, "unauthorized") })
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", nil))
}

func TestAuditRecordsRawResponsesAndHandlerFailures(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name       string
		handler    gin.HandlerFunc
		wantStatus int
		wantResult int
		wantError  int
	}{
		{"raw success", func(c *gin.Context) { c.Status(http.StatusNoContent) }, http.StatusNoContent, oplog.ResultSuccess, 0},
		{"raw failure", func(c *gin.Context) { c.Status(http.StatusForbidden) }, http.StatusForbidden, oplog.ResultFailure, 40300},
		{"render failure", func(c *gin.Context) { httpx.OK(c, make(chan int)) }, http.StatusOK, oplog.ResultFailure, 50000},
		{"panic", func(*gin.Context) { panic("handler panic") }, http.StatusOK, oplog.ResultFailure, 50000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			var records []oplog.Record
			writer := writerFunc(func(_ context.Context, r oplog.Record) error {
				records = append(records, r)
				return nil
			})
			router := gin.New()
			router.Use(middleware.Recovery(logger))
			router.POST("/", oplog.Middleware(writer, oplog.ActionTenantDelete, func(*gin.Context) (oplog.Actor, oplog.Target) {
				return oplog.Actor{Type: oplog.ActorPlatform, ID: 19, Name: "operator"}, oplog.Target{}
			}, logger), tc.handler)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/", nil))
			if len(records) != 1 || records[0].Result != tc.wantResult || records[0].ErrorCode != tc.wantError || records[0].Detail != nil {
				t.Fatalf("records = %+v", records)
			}
			if response.Code != tc.wantStatus || tc.name == "panic" && !strings.Contains(response.Body.String(), `"subCode":50000`) {
				t.Fatalf("response = %d %s", response.Code, response.Body)
			}
		})
	}
}

func TestPartialActionFailureKeepsRecoveryData(t *testing.T) {
	var got oplog.Record
	writer := writerFunc(func(_ context.Context, r oplog.Record) error { got = r; return nil })
	router := gin.New()
	router.POST("/", oplog.Middleware(writer, "mp.import_and_commit", func(*gin.Context) (oplog.Actor, oplog.Target) {
		return oplog.Actor{Type: oplog.ActorTenant, ID: 17}, oplog.Target{}
	}, slog.Default()), func(c *gin.Context) {
		oplog.SetFailure(c, httpx.SubWechatAPIError)
		httpx.OK(c, gin.H{"template_id": "7", "status": "commit_failed"})
	})
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("POST", "/", nil))
	if got.Result != oplog.ResultFailure || got.ErrorCode != httpx.SubWechatAPIError || !strings.Contains(w.Body.String(), "commit_failed") {
		t.Fatalf("%+v %s", got, w.Body)
	}
}
