package mpfiling

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"github.com/DATA-DOG/go-sqlmock"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

const paidXML = "<xml><AppId>platform</AppId><CreateTime>1700000010</CreateTime><InfoType>notify_3rd_wxa_auth</InfoType><appid>wx</appid><task_status>12</task_status><message>支付完成</message><taskid>original</taskid><apply_status>2</apply_status></xml>"

func TestPaidNoticeOnlyMatchesOriginalPendingTask(t *testing.T) {
	a := application{Kind: "annual", TaskID: "original", State: "authorizing"}
	a.SubmittedAt = time.Unix(1700000000, 0)
	if !a.matchesPaidNotice("wx", []byte(paidXML)) {
		t.Fatal("matched payment was ignored")
	}
	for _, raw := range []string{"<xml>", strings.Replace(paidXML, "original", "another", 1), strings.Replace(paidXML, ">wx<", ">other<", 1), strings.Replace(paidXML, "1700000010", "1699999999", 1), strings.Replace(paidXML, ">2<", ">4<", 1), strings.Replace(paidXML, ">12<", ">15<", 1), strings.Replace(paidXML, "notify_3rd_wxa_auth", "other", 1)} {
		if a.matchesPaidNotice("wx", []byte(raw)) {
			t.Fatal("unrelated event advanced payment", raw)
		}
	}
	for _, state := range []string{"refill", "auth_review", "passed", "failed", "draft", "unknown"} {
		a.State = state
		if a.matchesPaidNotice("wx", []byte(paidXML)) {
			t.Fatal(state)
		}
	}
}

type authQueryFake struct {
	WeChat
	result wxopen.VerificationResult
	err    error
}

func (f authQueryFake) QueryMiniProgramAuth(context.Context, string, string) (wxopen.VerificationResult, error) {
	return f.result, f.err
}

func TestAuthQueryFailureDiagnostic(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{&wxopen.APIError{ErrCode: 61004, ErrMsg: "sensitive"}, "61004"},
		{&json.UnmarshalTypeError{Field: "orderid", Value: "sensitive"}, "orderid"},
		{context.DeadlineExceeded, "超时"}, {errors.New("sensitive"), "请求"}, {nil, "缺少状态"},
	} {
		svc := Service{wx: authQueryFake{err: tc.err}}
		a := application{Kind: "annual", State: "auth_review", TaskID: "t"}
		err := svc.reconcile(t.Context(), Scope{AppID: "wx"}, a, "token")
		if !errors.Is(err, ErrWeChat) || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "sensitive") {
			t.Fatal(tc.want, err)
		}
	}
}

func TestAuthRecoverFromStoredNotice(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := NewService(NewMaterialLibrary(NewRepository(db, nil, nil), nil), nil, nil, nil)
	a := application{Kind: "annual", State: "paying", TaskID: "original"}
	a.SubmittedAt = time.Unix(1700000000, 0)
	a.AuthURL, a.PayURL = "auth", "pay"
	row := func(raw string) []byte { b, _ := json.Marshal(callback.Message{Raw: []byte(raw)}); return b }
	mock.ExpectQuery("SELECT payload FROM callback_event WHERE source=.*info_type=.*raw_encrypted.*received_at").WithArgs(callback.SourceComponent, notifyAuth, a.SubmittedAt).WillReturnRows(sqlmock.NewRows([]string{"payload"}).AddRow(row(strings.Replace(paidXML, "original", "other", 1))).AddRow(row(paidXML)))
	ok, err := svc.recoverAuthPayment(t.Context(), "wx", &a)
	if err != nil || !ok || a.State != "auth_review" || !a.Paid || a.AuthURL != "" || a.PayURL != "" {
		t.Fatal(ok, err, a.State)
	}
	if ok, err = svc.recoverAuthPayment(t.Context(), "wx", &a); err != nil || ok {
		t.Fatal("duplicate", ok, err)
	}
	if err = mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestQueryMismatchNeverUsesPaymentFallback(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	a := application{Kind: "annual", State: "authorizing", TaskID: "original"}
	a.SubmittedAt = time.Unix(1700000000, 0)
	for _, r := range []wxopen.VerificationResult{{AppID: "another", TaskStatus: num(12), ApplyStatus: num(2)}, {TaskID: "another", TaskStatus: num(12), ApplyStatus: num(2)}} {
		svc := NewService(NewMaterialLibrary(NewRepository(db, nil, nil), nil), authQueryFake{result: r}, nil, nil)
		if recovered, err := svc.syncProgress(t.Context(), Scope{AppID: "wx"}, a, "token"); recovered || !errors.Is(err, ErrWeChat) || !strings.Contains(err.Error(), "不匹配") {
			t.Fatal(recovered, err)
		}
	}
	if err = mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// 覆盖旧通知在刷新时恢复的完整写入路径，包括二次锁定时的归属和版本校验。
func TestRecoverPaymentPersistsOnlyOriginalRevision(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(strconv.FormatBool(changed), func(t *testing.T) {
			db, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			box, err := secretbox.New(strings.Repeat("ab", 32))
			if err != nil {
				t.Fatal(err)
			}
			repo := NewRepository(db, nil, box)
			svc := NewService(NewMaterialLibrary(repo, nil), authQueryFake{err: context.DeadlineExceeded}, nil, nil)
			bound := time.Unix(1699900000, 0)
			scope := Scope{AppID: "wx", TenantID: 42, Ownership: strconv.FormatInt(bound.UnixMicro(), 10)}
			a := application{ID: 7, Revision: 4, Kind: "annual", TaskID: "original", State: "authorizing", Step: 4}
			a.SubmittedAt = time.Unix(1700000000, 0)
			a.AuthURL = "old"
			payload, _ := json.Marshal(callback.Message{Raw: []byte(paidXML)})
			cipher, err := repo.seal(a.snapshot)
			if err != nil {
				t.Fatal(err)
			}
			mock.ExpectQuery("SELECT payload FROM callback_event").WillReturnRows(sqlmock.NewRows([]string{"payload"}).AddRow(payload))
			mock.ExpectBegin()
			mock.ExpectQuery("SELECT tenant_bound_at FROM authorizer").WillReturnRows(sqlmock.NewRows([]string{"tenant_bound_at"}).AddRow(bound))
			mock.ExpectQuery("SELECT ownership,actor_id").WillReturnRows(sqlmock.NewRows([]string{"ownership", "actor_id", "platform", "updated_by"}).AddRow(scope.Ownership, 5, false, "operator"))
			revision := a.Revision
			if changed {
				revision++
			}
			mock.ExpectQuery("SELECT id,revision").WillReturnRows(sqlmock.NewRows(strings.Split(applicationColumns, ",")).AddRow(a.ID, revision, a.Kind, a.State, a.Step, "{}", cipher, a.TaskID, "", "", "", "", "operator", a.SubmittedAt, false))
			if changed {
				mock.ExpectRollback()
			} else {
				mock.ExpectExec("UPDATE mp_filing_application").WithArgs("wx", "auth_review", 4, sqlmock.AnyArg(), sqlmock.AnyArg(), "original", "", "", "", "", "operator", 5, false, sqlmock.AnyArg(), false, 7, 42, "wx", scope.Ownership, 4).WillReturnResult(sqlmock.NewResult(0, 1))
				mock.ExpectCommit()
			}
			restored, err := svc.syncProgress(t.Context(), scope, a, "token")
			if changed && (restored || !errors.Is(err, ErrConflict)) || !changed && (!restored || err != nil) {
				t.Fatal(restored, err)
			}
			if err = mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCreatedAuthOrderNeedsReviewStatus(t *testing.T) {
	for _, status := range []*int{nil, num(0)} {
		svc := Service{wx: authQueryFake{result: wxopen.VerificationResult{TaskStatus: num(12), ApplyStatus: status}}}
		a := application{Kind: "annual", State: "authorizing", TaskID: "original"}
		if err := svc.reconcile(t.Context(), Scope{AppID: "wx"}, a, "token"); !errors.Is(err, ErrWeChat) {
			t.Fatal("created order without review status appeared current", err)
		}
	}
}
