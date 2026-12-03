//go:build integration

package oplog_test

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func TestOperationLogAppendAndList(t *testing.T) {
	db := testdb.Open(t)
	const action = "itest.oplog.append-and-list"
	clean := func() { testdb.Exec(t, db, `DELETE FROM operation_log WHERE action = ?`, action) }
	clean()
	t.Cleanup(clean)
	repo := oplog.NewRepository(db, testdb.IDGen(t, db, "operation_log"))
	ctx := context.Background()
	first := time.Date(2026, 12, 1, 12, 0, 0, 123456000, time.UTC)
	later := first.Add(time.Second)
	tenantID := int64(7500000000000001)
	otherTenantID := tenantID + 1
	const actorID = int64(7500000000000002)
	actor := oplog.Actor{Type: oplog.ActorTenant, ID: actorID, Name: "138****0000"}
	target := oplog.Target{TenantID: &tenantID, AppID: "wx_app"}
	detail := map[string]any{"member_id": "7500000000000003", "phone": "139****0001"}
	longRequestID := strings.Repeat("r", 72)
	for _, r := range []oplog.Record{
		{Actor: actor, Target: target, Result: oplog.ResultFailure, CreatedAt: later, ErrorCode: 40904, RequestID: longRequestID, IP: "2001:db8::1", Detail: detail},
		{Actor: actor, Target: target, Result: oplog.ResultSuccess, CreatedAt: first},
		{Actor: actor, Target: target, Result: oplog.ResultSuccess, CreatedAt: first},
		{Actor: oplog.Actor{Type: oplog.ActorPlatform, ID: actorID, Name: "operator"}, Target: target, CreatedAt: later},
		{Actor: oplog.Actor{Type: oplog.ActorTenant, ID: actorID + 1, Name: "138****0001"}, Target: target, CreatedAt: later},
		{Actor: actor, Target: oplog.Target{TenantID: &tenantID, AppID: "wx_other"}, CreatedAt: later},
		{Actor: actor, Target: oplog.Target{TenantID: &otherTenantID, AppID: target.AppID}, CreatedAt: later},
		{Actor: actor, Target: oplog.Target{AppID: target.AppID}, CreatedAt: later},
		{Actor: actor, Target: target, CreatedAt: later.Add(time.Second)},
		{Actor: actor, Target: target, CreatedAt: first.Add(-time.Second)},
	} {
		r.Action = action
		if err := repo.Append(ctx, r); err != nil {
			t.Fatalf("Append(%+v): %v", r, err)
		}
	}

	filter := oplog.Filter{ActorType: oplog.ActorTenant, ActorID: actorID, AppID: target.AppID, From: first, To: later, Limit: 1}
	records, total, err := repo.List(ctx, tenantID, filter)
	if err != nil || total != 3 || len(records) != 1 {
		t.Fatalf("List() = %+v, %d, %v", records, total, err)
	}
	got := records[0]
	want := oplog.Record{ID: got.ID, Actor: actor, Target: target, Action: action,
		Detail: detail, Result: oplog.ResultFailure, ErrorCode: 40904, RequestID: longRequestID[:64], IP: "2001:db8::1", CreatedAt: got.CreatedAt}
	if got.ID <= 0 || !reflect.DeepEqual(got, want) || !got.CreatedAt.Equal(later) {
		t.Fatalf("record = %+v, want %+v at %s", got, want, later)
	}

	filter.Limit, filter.Offset = 2, 1
	records, total, err = repo.List(ctx, tenantID, filter)
	if err != nil || total != 3 || len(records) != 2 {
		t.Fatalf("List(second page) = %+v, %d, %v", records, total, err)
	}
	if records[0].ID <= records[1].ID || records[1].ID <= got.ID {
		t.Fatalf("order by time, then id: first page id = %d, second page ids = %d, %d", got.ID, records[0].ID, records[1].ID)
	}
	for _, r := range records {
		if r.Detail != nil || r.Result != oplog.ResultSuccess || !r.CreatedAt.Equal(first) {
			t.Fatalf("older record = %+v, want success and empty detail at %s", r, first)
		}
	}
	filter.Offset = 3
	if records, total, err = repo.List(ctx, tenantID, filter); err != nil || total != 3 || len(records) != 0 || records == nil {
		t.Fatalf("List(past end) = %#v, %d, %v", records, total, err)
	}
}

func TestOperationLogAppendRejectsInvalidDetail(t *testing.T) {
	db := testdb.Open(t)
	repo := oplog.NewRepository(db, testdb.IDGen(t, db, "operation_log"))
	r := oplog.Record{Detail: map[string]any{"invalid": make(chan int)}}
	if err := repo.Append(context.Background(), r); err == nil || !strings.Contains(err.Error(), "unsupported type") {
		t.Fatalf("Append() error = %v, want JSON encoding error", err)
	}
}
