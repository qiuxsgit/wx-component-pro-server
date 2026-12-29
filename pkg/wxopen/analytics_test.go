package wxopen

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAdStatsPagination(t *testing.T) {
	n := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		var payload map[string]any
		q := r.URL.Query()
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || r.Method != "POST" || r.URL.Path != "/wxa/operationams" || q.Get("action") != "agency_get_adpos_genenral" || q.Get("access_token") != "test&me" || payload["page"] != float64(n) || payload["page_size"] == nil || payload["start_date"] != "2020-03-10" || payload["end_date"] != "2020-03-11" {
			t.Errorf("unexpected request: %s, %v, %v", r.URL, payload, err)
		}
		switch n {
		case 1:
			_, _ = io.WriteString(w, `{"base_resp":{"ret":0},"list":[{"date":"2020-03-11","ad_slot":"banner","publisher_income":0}],"total_num":2}`)
		case 2:
			_, _ = io.WriteString(w, `{"ret":0,"list":[{"date":"2020-03-10","ad_slot":"banner"}],"total_num":2}`)
		default:
			t.Error("unexpected extra page")
			w.WriteHeader(500)
		}
	}))
	defer s.Close()
	got, err := NewClient(WithBaseURL(s.URL)).AdStats(t.Context(), "test&me", "2020-03-10", "2020-03-11")
	if err != nil || len(got) != 2 || got[0].Income == nil || *got[0].Income != 0 || got[1].Income != nil {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestAdStatsPartialFailure(t *testing.T) {
	for _, tc := range []struct {
		body string
		code int
	}{
		{`{"errcode":48001,"errmsg":"secret"}`, 48001},
		{`{"ret":1735,"err_msg":"secret"}`, 1735},
		{`{"base_resp":{"ret":1807,"err_msg":"secret"}}`, 1807},
		{`{"total_num":2,"list":[]}`, 0},
		{`{"total_num":3,"list":[{}]}`, 0},
	} {
		t.Run(tc.body, func(t *testing.T) {
			n := 0
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n++
				if n == 1 {
					_, _ = io.WriteString(w, `{"total_num":2,"list":[{"date":"2020-03-11","publisher_income":300}]}`)
					return
				}
				_, _ = io.WriteString(w, tc.body)
			}))
			defer s.Close()
			rows, err := NewClient(WithBaseURL(s.URL)).AdStats(t.Context(), "secret", "2020-03-10", "2020-03-11")
			var api *APIError
			if rows != nil || err == nil || strings.Contains(err.Error(), "secret") || tc.code != 0 && (!errors.As(err, &api) || api.ErrCode != tc.code) {
				t.Fatalf("rows %v, error %v", rows, err)
			}
		})
	}
}
