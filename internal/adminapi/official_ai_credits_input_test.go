package adminapi

import (
	"encoding/json"
	"testing"
)

func TestCreditReconciliationInput(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want string
	}{
		{`{"release":true}`, "release"},
		{`{"usage":[{"index":0,"image_usage":{"output_images":1},"service_tier":"default"}]}`, "image"},
		{`{"usage":[{"index":1,"usage":{"input_hit":0,"input_miss":1,"output":2}}]}`, "text"},
		{`{"release":true,"usage":[{"index":0,"image_usage":{"output_images":1}}]}`, ""},
		{`{"usage":[{"index":0,"image_usage":{"output_images":1},"usage":{}}]}`, ""},
		{`{"usage":[{"image_usage":{"output_images":1}}]}`, ""},
		{`{"usage":[{"index":1,"usage":{"output":2}}]}`, ""},
	} {
		var in creditReconciliation
		if err := json.Unmarshal([]byte(tc.raw), &in); err != nil {
			t.Fatal(err)
		}
		stages, err := in.stages()
		if tc.want == "" {
			if err == nil {
				t.Errorf("accepted %s", tc.raw)
			}
			continue
		}
		if err != nil || len(stages) != 1 {
			t.Fatalf("%s: %v", tc.raw, err)
		}
		s := stages[0]
		if tc.want == "release" && !s.Release ||
			tc.want == "image" && (s.ImageUsage == nil || s.ImageUsage.OutputImages != 1 || s.ServiceTier != "default") ||
			tc.want == "text" && (s.Index != 1 || s.Usage.Output != 2) {
			t.Errorf("%s parsed as %+v", tc.raw, s)
		}
	}
}
