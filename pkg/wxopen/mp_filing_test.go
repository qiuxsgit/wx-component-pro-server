package wxopen

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func filingMock(t *testing.T, path, method, response string, check func(*http.Request)) *Client {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path || r.Method != method || r.URL.Query().Get("access_token") != "test-secret" || len(r.URL.Query()) != 1 {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		if check != nil {
			check(r)
		}
		_, _ = io.WriteString(w, response)
	}))
	t.Cleanup(s.Close)
	return NewClient(WithBaseURL(s.URL))
}

func filingPayload(t *testing.T, want string) func(*http.Request) {
	return func(r *http.Request) {
		var got, expected map[string]any
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		if err := json.Unmarshal([]byte(want), &expected); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, expected) {
			t.Errorf("payload=%v, want %v", got, expected)
		}
	}
}

func TestFilingQueryWire(t *testing.T) {
	ctx := t.Context()
	const token = "test-secret"
	for _, along := range []bool{false, true} {
		req := `{"along_with_auth":false}`
		resp, url := `{"task_id":"face"}`, ""
		if along {
			resp, url = `{"task_id":"face","verify_url":"url"}`, "url"
			req = `{"along_with_auth":true}`
		}
		c := filingMock(t, "/wxa/icp/create_icp_verifytask", "POST", resp, filingPayload(t, req))
		result, err := c.CreateICPVerifyTask(ctx, token, along)
		if err != nil || result.TaskID != "face" || result.VerifyURL != url {
			t.Fatal(result, err)
		}
	}
	c := filingMock(t, "/wxa/icp/query_icp_verifytask", "POST", `{"face_status":0}`, filingPayload(t, `{"task_id":"face"}`))
	face, err := c.QueryICPVerifyTask(ctx, token, "face")
	if err != nil || face.IsFinish != nil || face.FaceStatus == nil || *face.FaceStatus != 0 || face.AlongWithAuthResult != nil {
		t.Fatal(face, err)
	}
	c = filingMock(t, "/wxa/sec/queryauth", "POST", `{"task_status":15,"auth_url":"url","orderid":9007199254740993}`, filingPayload(t, `{"taskid":"auth"}`))
	a, err := c.QueryMiniProgramAuth(ctx, token, "auth")
	if err != nil || a.TaskStatus == nil || *a.TaskStatus != 15 || a.ApplyStatus != nil || a.OrderID == nil || *a.OrderID != 9007199254740993 || a.AuthURL != "url" {
		t.Fatal(a, err)
	}
	c = filingMock(t, "/wxa/sec/query_auth_and_icp", "POST", `{"procedure_status":24,"icp_audit":{"sms_verify_status":0,"audit_data":[{"key_name":"名称","error":"错","suggest":"修改"}]}}`, filingPayload(t, `{"procedure_id":"proc"}`))
	combined, err := c.QueryAuthAndICP(ctx, token, "proc")
	if err != nil || combined.ProcedureStatus == nil || *combined.ProcedureStatus != 24 || combined.ICPAudit == nil || combined.ICPAudit.SMSVerifyStatus == nil || *combined.ICPAudit.SMSVerifyStatus != 0 || len(combined.ICPAudit.AuditData) != 1 || combined.ICPAudit.AuditData[0].Suggest != "修改" {
		t.Fatal(combined, err)
	}
	c = filingMock(t, "/wxa/icp/get_icp_entrance_info", "GET", `{"info":{"status":4,"available":0}}`, nil)
	entrance, err := c.GetICPEntranceInfo(ctx, token)
	if err != nil || entrance.Status == nil || *entrance.Status != 4 || entrance.Available == nil || *entrance.Available != 0 || entrance.SMSVerifyStatus != nil {
		t.Fatal(entrance, err)
	}
	for _, applets := range []string{`{"base_info":{"record_number":"number"}}`, `[{"base_info":{"record_number":"number"}}]`} {
		c = filingMock(t, "/wxa/icp/get_online_icp_order", "GET", `{"icp_applets":`+applets+`}`, nil)
		order, err := c.GetOnlineICPOrder(ctx, token)
		if err != nil || len(order.ICPApplets) != 1 || order.ICPApplets[0].BaseInfo.RecordNumber != "number" {
			t.Fatal(order, err)
		}
	}
}

func TestFilingErrors(t *testing.T) {
	const reply = `{"errcode":86201,"errmsg":"invalid","hints":[{"errcode":2,"err_field":"icp_subject.base_info.name","errmsg":"required"}]}`
	for _, combined := range []bool{false, true} {
		path := "/wxa/icp/apply_icp_filing"
		if combined {
			path = "/wxa/sec/submit_auth_and_icp"
		}
		c := filingMock(t, path, "POST", reply, nil)
		var err error
		var hints []FilingHint
		if combined {
			out, e := c.SubmitAuthAndICP(t.Context(), "test-secret", CombinedData{})
			err, hints = e, out.Hints
		} else {
			out, e := c.ApplyFiling(t.Context(), "test-secret", FilingData{})
			err, hints = e, out.Hints
		}
		var api *APIError
		if !errors.As(err, &api) || api.ErrCode != 86201 || len(hints) != 1 || hints[0].ErrField != "icp_subject.base_info.name" || hints[0].ErrMsg != "required" {
			t.Fatal(hints, err)
		}
	}
	c := filingMock(t, "/wxa/icp/apply_icp_filing", "POST", "{}", nil)
	if _, err := c.ApplyFiling(t.Context(), "test-secret", FilingData{}); err == nil {
		t.Fatal("empty response accepted")
	}
	c = filingMock(t, "/wxa/icp/apply_icp_filing", "POST", `{"errcode":0}`, nil)
	if _, err := c.ApplyFiling(t.Context(), "test-secret", FilingData{}); err != nil {
		t.Fatal(err)
	}
}

func TestFilingMultipart(t *testing.T) {
	for _, auth := range []bool{false, true} {
		path := "/wxa/icp/upload_icp_media"
		response := `{"media_id":"right","mediaid":"wrong"}`
		if auth {
			path = "/wxa/sec/uploadauthmaterial"
			response = `{"mediaid":"right","media_id":"wrong"}`
		}
		c := filingMock(t, path, "POST", response, func(r *http.Request) {
			file, header, err := r.FormFile("media")
			if err != nil {
				t.Error(err)
				return
			}
			defer func() {
				if closeErr := file.Close(); closeErr != nil {
					t.Error(closeErr)
				}
			}()
			data, err := io.ReadAll(file)
			if err != nil || string(data) != "bytes" || header.Filename != "file.jpg" {
				t.Error("wrong file", err)
			}
			fields := r.MultipartForm.Value
			if auth {
				if len(fields) != 0 {
					t.Errorf("unexpected fields %v", fields)
				}
			} else if len(fields) != 3 || r.FormValue("icp_order_field") != "icp_subject.principal_info.certificate_photo_back" || r.FormValue("certificate_type") != "2" || r.FormValue("type") != "image" {
				t.Errorf("fields=%v", fields)
			}
		})
		var id string
		var err error
		cert := 2
		if auth {
			id, err = c.UploadAuthMaterial(t.Context(), "test-secret", "file.jpg", strings.NewReader("bytes"))
		} else {
			id, err = c.UploadICPMedia(t.Context(), "test-secret", "file.jpg", FilingMedia{"image", "icp_subject.principal_info.certificate_photo_back", &cert}, strings.NewReader("bytes"))
		}
		if err != nil || id != "right" {
			t.Fatal(id, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	c := filingMock(t, "/wxa/sec/uploadauthmaterial", "POST", "{}", nil)
	_, err := c.UploadAuthMaterial(ctx, "test-secret", "file.jpg", strings.NewReader("bytes"))
	if err == nil || strings.Contains(err.Error(), "test-secret") {
		t.Fatal("transport error leaks token or missing error")
	}
}

func TestFilingDictionaries(t *testing.T) {
	for _, tc := range []struct {
		path string
		call func(*Client, context.Context, string) ([]FilingOption, error)
	}{
		{"query_icp_certificate_types", (*Client).ICPCertificateTypes}, {"query_icp_subject_types", (*Client).ICPSubjectTypes},
		{"query_icp_nrlx_types", (*Client).ICPApprovalTypes}, {"query_icp_service_content_types", (*Client).ICPServiceContentTypes},
	} {
		c := filingMock(t, "/wxa/icp/"+tc.path, "GET", `{"items":[{"type":2,"subject_type":4,"parent_type":0,"name":"x","remark":"y"}]}`, nil)
		items, err := tc.call(c, t.Context(), "test-secret")
		if err != nil || len(items) != 1 || items[0].Type != 2 || items[0].SubjectType == nil || *items[0].SubjectType != 4 || items[0].ParentType == nil || items[0].Remark != "y" {
			t.Fatal(items, err)
		}
	}
	c := filingMock(t, "/wxa/icp/query_icp_district_code", "GET", `{"items":[{"code":110000,"sub_list":[{"code":110100}]}]}`, nil)
	items, err := c.ICPDistricts(t.Context(), "test-secret")
	if err != nil || len(items) != 1 || len(items[0].SubList) != 1 || items[0].SubList[0].Code != 110100 {
		t.Fatal(items, err)
	}
	c = filingMock(t, "/wxa/sec/authidentitytree", "GET", `{"identity_tree_list":[{"node_id":1,"node_list":[{"name":"导演","leaf_info":{"requirement":"证明"}}]}]}`, nil)
	nodes, err := c.AuthIdentityTree(t.Context(), "test-secret")
	if err != nil || len(nodes) != 1 || len(nodes[0].NodeList) != 1 || nodes[0].NodeList[0].LeafInfo == nil || nodes[0].NodeList[0].LeafInfo.Requirement != "证明" {
		t.Fatal(nodes, err)
	}
}

func TestFilingDoesNotFollowRedirect(t *testing.T) {
	var destination = httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("followed submission redirect") }))
	defer destination.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, destination.URL, http.StatusTemporaryRedirect)
	}))
	defer origin.Close()
	_, err := NewClient(WithBaseURL(origin.URL)).ApplyFiling(t.Context(), "test-secret", FilingData{})
	if err == nil || strings.Contains(err.Error(), "test-secret") {
		t.Fatal("redirect should fail without credentials")
	}
}

func TestQueryAuthPaidOrder(t *testing.T) {
	for _, order := range []string{`9007199254740993`, `"9007199254740993"`} {
		c := filingMock(t, "/wxa/sec/queryauth", "POST", `{"errcode":0,"task_status":12,"apply_status":2,"orderid":`+order+`}`, nil)
		r, err := c.QueryMiniProgramAuth(t.Context(), "test-secret", "task")
		if err != nil || r.OrderID == nil || *r.OrderID != 9007199254740993 || r.ApplyStatus == nil || *r.ApplyStatus != 2 {
			t.Fatal(order, r, err)
		}
	}
}
