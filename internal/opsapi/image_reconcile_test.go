package opsapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/officialcontent"
)

func TestImageReconcileAuthorizesBeforeProcessing(t *testing.T) {
	called := 0
	a := New(Deps{Token: "local-ops", Logger: slog.Default(), ImageReconcile: func(_ context.Context, limit int) (officialcontent.ImageReconcileStats, error) {
		called++
		if limit != 10 {
			t.Fatalf("limit=%d", limit)
		}
		return officialcontent.ImageReconcileStats{Processed: 1}, nil
	}})
	r := gin.New()
	a.Register(r.Group("/ops"))
	for _, tc := range []struct {
		token, body string
		code, calls int
	}{
		{"wrong", `{"limit":10}`, 401, 0},
		{"local-ops", `{"limit":101}`, 400, 0},
		{"local-ops", `{"limit":10}`, 200, 1},
	} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/ops/official-image-jobs/reconcile", strings.NewReader(tc.body))
		req.Header.Set(TokenHeader, tc.token)
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		var envelope struct {
			Code int
			Data officialcontent.ImageReconcileStats
		}
		if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil || envelope.Code != tc.code || called != tc.calls {
			t.Fatalf("response=%s called=%d err=%v", w.Body.String(), called, err)
		}
		if tc.code == 200 && envelope.Data.Processed != 1 {
			t.Fatal("missing reconciliation statistics")
		}
	}
}
