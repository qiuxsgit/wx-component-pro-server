package officialcontent

import (
	"encoding/json"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

func TestToAPIsResultRejectsUnboundTask(t *testing.T) {
	jobs := ImageJobs{}
	for _, task := range []oaedit.ToAPIsImageTask{
		{ID: "", State: "completed"},
		{ID: " ", State: "completed"},
	} {
		if err := jobs.ApplyToAPIsResult(t.Context(), 17, task); err != ErrNotFound {
			t.Fatalf("missing task ID must be rejected before storage access: %v", err)
		}
	}
}

func TestToAPIsSettlementDistinguishesUsageFromRefund(t *testing.T) {
	for _, tc := range []struct {
		name, state, billing, usage, want string
		delivered                         bool
	}{
		{"confirmed request", "completed", "settled", `{"charge_type":"per_request","requests":1}`, "charge", true},
		{"confirmed image", "completed", "settled", `{"charge_type":"per_image","results":1}`, "charge", true},
		{"missing billing", "completed", "", `{"charge_type":"per_request","requests":1}`, "review", true},
		{"missing usage", "completed", "settled", `null`, "review", true},
		{"multiple images", "completed", "settled", `{"charge_type":"per_image","results":2}`, "review", true},
		{"not delivered", "completed", "settled", `{"charge_type":"per_request","requests":1}`, "review", false},
		{"confirmed refund", "failed", "refunded", `null`, "release", false},
		{"unconfirmed failure", "failed", "", `null`, "review", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settlement := toAPIsSettlement(oaedit.ToAPIsImageTask{State: tc.state, BillingStatus: tc.billing, Usage: json.RawMessage(tc.usage)}, tc.delivered)
			if string(settlement.Disposition) != tc.want {
				t.Fatalf("disposition = %q, want %q", settlement.Disposition, tc.want)
			}
			if tc.want == "charge" && (settlement.Usage == nil || settlement.Usage.OutputImages != 1) {
				t.Fatalf("expected one delivered image, got %+v", settlement.Usage)
			}
		})
	}
}
