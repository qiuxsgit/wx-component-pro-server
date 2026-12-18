package oaedit

import (
	"context"
	"encoding/json"
	"time"
)

func (r *ModelRepository) SaveModelAccess(ctx context.Context, a ModelAccess) error {
	payload, err := json.Marshal(a.AccessPayload)
	if err != nil {
		return err
	}
	sealed, err := r.box.Seal(string(payload))
	if err != nil {
		return err
	}
	return r.ids.Insert(ctx, "oa_ai_model_access", func(id int64) error {
		_, err := r.db.ExecContext(ctx, `INSERT INTO oa_ai_model_access
            (id,tenant_id,actor_id,appid,run_key,round_no,operation,agent_name,provider_name,model,started_at,duration_ms,
            method,http_status,state,request_id,client_request_id,truncated,payload_enc) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			id, a.WorkspaceID, a.UserID, a.AppID, a.RunKey, a.Round, a.Operation, a.AgentName, a.ProviderName, a.Model,
			a.StartedAt.UnixMilli(), a.DurationMS, a.Method, a.HTTPStatus, a.State, a.RequestID, a.ClientRequestID, a.Truncated, sealed)
		return err
	})
}

type AccessFilter struct {
	From, Until           time.Time
	WorkspaceID, UserID   *int64
	Model, State, Request string
	Limit, Offset         int
}

func (r *ModelRepository) ListModelAccess(ctx context.Context, f AccessFilter) ([]ModelAccess, int64, error) {
	where := ` WHERE m.started_at>=? AND m.started_at<?`
	args := []any{f.From.UnixMilli(), f.Until.UnixMilli()}
	if f.WorkspaceID != nil {
		where += " AND m.tenant_id=?"
		args = append(args, *f.WorkspaceID)
	}
	if f.UserID != nil {
		where += " AND m.actor_id=?"
		args = append(args, *f.UserID)
	}
	if f.Model != "" {
		where += " AND m.model=?"
		args = append(args, f.Model)
	}
	if f.State != "" {
		where += " AND m.state=?"
		args = append(args, f.State)
	}
	if f.Request != "" {
		where += " AND (m.run_key=? OR m.request_id=? OR m.client_request_id=?)"
		args = append(args, f.Request, f.Request, f.Request)
	}
	var total int64
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM oa_ai_model_access m`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := r.db.QueryContext(ctx, `SELECT m.id,m.tenant_id,COALESCE(t.name,''),m.actor_id,COALESCE(ac.nickname,''),m.appid,
        m.run_key,m.round_no,m.operation,m.agent_name,m.provider_name,m.model,m.started_at,m.duration_ms,m.method,
        m.http_status,m.state,m.request_id,m.client_request_id,m.truncated
        FROM oa_ai_model_access m LEFT JOIN tenant t ON t.id=m.tenant_id LEFT JOIN account ac ON ac.id=m.actor_id`+
		where+` ORDER BY m.started_at DESC,m.id DESC LIMIT ? OFFSET ?`, append(args, f.Limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close() //nolint:errcheck // Read-only cursor.
	items := make([]ModelAccess, 0, f.Limit)
	for rows.Next() {
		var a ModelAccess
		var started int64
		if err := rows.Scan(&a.ID, &a.WorkspaceID, &a.WorkspaceName, &a.UserID, &a.UserName, &a.AppID,
			&a.RunKey, &a.Round, &a.Operation, &a.AgentName, &a.ProviderName, &a.Model, &started, &a.DurationMS, &a.Method,
			&a.HTTPStatus, &a.State, &a.RequestID, &a.ClientRequestID, &a.Truncated); err != nil {
			return nil, 0, err
		}
		a.StartedAt = time.UnixMilli(started).UTC()
		items = append(items, a)
	}
	return items, total, rows.Err()
}

func (r *ModelRepository) ModelAccessDetail(ctx context.Context, id int64) (AccessPayload, error) {
	var detail AccessPayload
	var sealed string
	if err := r.db.QueryRowContext(ctx, "SELECT payload_enc FROM oa_ai_model_access WHERE id=?", id).Scan(&sealed); err != nil {
		return detail, err
	}
	raw, err := r.box.Open(sealed)
	if err != nil {
		return detail, err
	}
	err = json.Unmarshal([]byte(raw), &detail)
	return detail, err
}
