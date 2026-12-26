package mpfiling

import (
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func TestFilingCallbacks(t *testing.T) {
	for _, tc := range []struct{ kind, raw string }{
		{"notify_3rd_wxa_auth", "<xml><appid>wx</appid><taskid>x</taskid></xml>"},
		{"notify_3rd_wxa_auth_and_icp", "<xml><appid>wx</appid><procedure_id>x</procedure_id></xml>"},
		{"notify_icpfiling_verify_result", "<xml><verify_appid>wx</verify_appid><task_id>x</task_id></xml>"},
		{"notify_apply_icpfiling_result", `{"authorizer_appid":"wx","beian_status":6}`},
		{"notify_3rd_wxa_wxverify", "<xml><appid>wx</appid><expired>123</expired></xml>"},
	} {
		ev, err := parseNotice(&callback.Message{InfoType: tc.kind, Raw: []byte(tc.raw)})
		if err != nil || ev.appID != "wx" {
			t.Fatal(tc, ev, err)
		}
	}
	a := application{Kind: "combined", State: "bureau_review", ProcedureID: "x"}
	for _, stage := range []int{22, 16, 24, 24, 26, 23, 20} {
		a.combinedResult(wxopen.CombinedResult{ProcedureStatus: num(stage)})
		if stage == 22 && a.State != "bureau_review" {
			t.Fatal("rolled back")
		}
	}
	if a.State != "passed" || len(a.Refs) > 0 {
		t.Fatal("terminal replay")
	}
}
