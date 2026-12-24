package userapi

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestMCPApprovalCannotOverrideParameters(t *testing.T) {
	for body, want := range map[string]string{`{"decision":"approve"}`: "approve", `{"decision":"cancel"}`: "cancel", `{"decision":"approve","appid":"other"}`: "", `{"decision":"approve"}{}`: "", `{"confirmed":true}`: ""} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/", strings.NewReader(body))
		if approvalDecision(c) != "" {
			t.Fatal("missing workspace header")
		}
		c.Request.Header.Set("X-Workspace-Request", "1")
		c.Request.Header.Set("Content-Type", "application/json")
		if got := approvalDecision(c); got != want {
			t.Errorf("%s: got %s", body, got)
		}
	}
}
func TestMCPWritingOperation(t *testing.T) {
	for body, want := range map[string]bool{`{"operation":"write","instruction":"文章","request_id":"01e88ccd-673c-4b9d-b579-2d1c3ce1f218"}`: true, `{"operation":"write","instruction":"文章","request_id":"bad"}`: false, `{"operation":"write","request_id":"01e88ccd-673c-4b9d-b579-2d1c3ce1f218"}`: false, `{"operation":"draft","instruction":"文章","request_id":"01e88ccd-673c-4b9d-b579-2d1c3ce1f218"}`: false} {
		req, _, err := writingRequest(json.RawMessage(body))
		if (err == nil) != want || want && (!req.Platform || req.Instruction != "文章") {
			t.Error(body, req, err)
		}
	}
}
