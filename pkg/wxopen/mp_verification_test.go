package wxopen

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMPFilingWire(t *testing.T) {
	for _, tc := range []struct {
		path, id string
		combined bool
	}{
		{"/wxa/sec/wxaauth", "", false}, {"/wxa/sec/reauth", "auth-task", false},
		{"/wxa/sec/submit_auth_and_icp", "", true}, {"/wxa/sec/submit_auth_and_icp", "procedure", true},
	} {
		t.Run(tc.path+tc.id, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.URL.Path != tc.path || r.URL.Query().Get("access_token") != "token" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				var raw map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
					t.Error(err)
					return
				}
				var body struct{ AuthData AuthData }
				if err := json.Unmarshal(raw["auth_data"], &body.AuthData); err != nil {
					t.Error(err)
					return
				}
				if body.AuthData.PayType != 2 {
					t.Errorf("pay_type=%d", body.AuthData.PayType)
				}
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(raw["auth_data"], &fields); err != nil {
					t.Error(err)
					return
				}
				if fields["service_appid"] != nil || raw["procedure_id"] != nil || (fields["taskid"] != nil) != (tc.id != "") || body.AuthData.TaskID != tc.id {
					t.Error("invalid refill/payment fields")
				}
				_, _ = w.Write([]byte(`{"errcode":0,"taskid":"task","procedure_id":"proc"}`))
			}))
			defer s.Close()
			c := NewClient(WithBaseURL(s.URL))
			a := AuthData{TaskID: tc.id}
			if tc.combined {
				_, err := c.SubmitAuthAndICP(t.Context(), "token", CombinedData{AuthData: a})
				if err != nil {
					t.Fatal(err)
				}
			} else {
				_, err := c.VerifyMiniProgram(t.Context(), "token", a, tc.id != "")
				if err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestGetMPReleaseTime(t *testing.T) {
	for _, tc := range []struct {
		body string
		want int64
		fail bool
	}{
		{`{"errcode":0,"exp_info":{"exp_time":8},"release_info":{"release_time":1640763902}}`, 1640763902, false},
		{`{"errcode":0,"release_info":{"release_time":0}}`, 0, false},
		{`{"errcode":0,"exp_info":{"exp_time":8}}`, 0, true},
		{`{"errcode":-1,"errmsg":"system error"}`, 0, true},
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			if r.Method != http.MethodPost || r.URL.Path != "/wxa/getversioninfo" || r.URL.Query().Get("access_token") != "mock" || json.NewDecoder(r.Body).Decode(&body) != nil || body == nil || len(body) != 0 {
				t.Error("expected POST {} with authorizer token")
			}
			_, _ = w.Write([]byte(tc.body))
		}))
		got, err := NewClient(WithBaseURL(s.URL)).GetMPReleaseTime(t.Context(), "mock")
		s.Close()
		if got != tc.want || (err != nil) != tc.fail {
			t.Fatal(tc, got, err)
		}
	}
}
