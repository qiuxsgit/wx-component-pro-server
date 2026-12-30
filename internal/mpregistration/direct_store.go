package mpregistration

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
)

// Only the masked subject and indexed lookup key are stored outside the sealed payload.
type directData struct {
	Input       DirectInput
	TaskID, URL string
}

func (s *Service) seal(d directData) (string, error) {
	raw, err := json.Marshal(d)
	if err != nil {
		return "", err
	}
	return s.deps.Box.Seal(string(raw))
}
func (s *Service) readData(ctx context.Context, id int64) (directData, error) {
	var payload string
	var d directData
	if err := s.deps.Store.db.QueryRowContext(ctx, "SELECT direct_data FROM mp_registration_attempt WHERE id=?", id).Scan(&payload); err != nil {
		return d, err
	}
	raw, err := s.deps.Box.Open(payload)
	if err != nil {
		return d, err
	}
	err = json.Unmarshal([]byte(raw), &d)
	return d, err
}

func (s *Service) details(ctx context.Context, row storedAttempt, a *Attempt) error {
	var events []byte
	var updated time.Time
	if err := s.deps.Store.db.QueryRowContext(ctx, "SELECT events,updated_at FROM mp_registration_attempt WHERE id=?", row.ID).Scan(&events, &updated); err != nil {
		return err
	}
	var history []Event
	if len(events) > 0 {
		if err := json.Unmarshal(events, &history); err != nil {
			return err
		}
	}
	a.Events = append([]Event{{CreatedAt: a.CreatedAt, ActorName: a.ActorName, Message: "发起注册"}}, history...)
	if row.Kind == Official && row.Status != Awaiting && len(history) == 0 {
		a.Events = append(a.Events, Event{CreatedAt: updated, ActorName: "系统", Message: "更新注册结果"})
	}
	if row.Status == Partial && a.Status == Succeeded {
		a.Events = append(a.Events, Event{CreatedAt: updated, ActorName: "系统", Message: "账号已加入工作空间"})
	}
	if a.Kind == Personal && a.Status == Awaiting && !row.pastDue {
		d, err := s.readData(ctx, a.ID)
		if err != nil {
			return err
		}
		if validVerificationURL(d.URL) {
			a.AuthorizeURL = d.URL
		}
	}
	return nil
}

func actorLabel(actor Actor) string {
	if actor.Platform {
		return fmt.Sprintf("平台管理员 #%d", actor.AccountID)
	}
	return fmt.Sprintf("工作空间成员 #%d", actor.AccountID)
}
func eventJSON(name, msg string) string {
	b, _ := json.Marshal(Event{CreatedAt: time.Now(), ActorName: name, Message: msg})
	return string(b)
}

func (r *Repository) cancel(ctx context.Context, actor Actor, id int64) error {
	_, err := r.db.ExecContext(ctx, `UPDATE mp_registration_attempt SET status='cancelled',message='本次注册已取消',
 active_source_appid=NULL,updated_at=NOW(6),events=JSON_ARRAY_APPEND(COALESCE(events,JSON_ARRAY()),'$',CAST(? AS JSON))
 WHERE id=? AND tenant_id=? AND kind='official' AND status='awaiting_confirmation' AND expires_at>NOW(6)`,
		eventJSON(actorLabel(actor), "取消本次注册"), id, actor.TenantID)
	return err
}

func (actor Actor) scope(source string) authorizer.RegistrationScope {
	return authorizer.RegistrationScope{TenantID: actor.TenantID, AccountID: actor.AccountID, SessionVersion: actor.SessionVersion, Platform: actor.Platform, SourceAppID: source}
}

func (r *Repository) insertDirect(ctx context.Context, actor Actor, d DirectInput, payload string) (int64, *Conflict, error) {
	key := d.key()
	var id int64
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return 0, nil, err
	}
	defer tx.Rollback() //nolint:errcheck // commit releases the transaction
	if err = authorizer.LockRegistrationScope(ctx, tx, actor.scope("")); err != nil {
		return 0, nil, err
	}
	err = r.ids.Insert(ctx, attemptTable, func(next int64) error {
		id = next
		_, e := tx.ExecContext(ctx, `INSERT INTO mp_registration_attempt
 (id,tenant_id,account_id,platform_actor,actor_version,kind,source_appid,source_name,state_hash,subject_hash,direct_data,status,message,expires_at,created_at,updated_at)
 VALUES (?,?,?,?,?,?,'',?,UNHEX(REPEAT('00',32)),?,?,'processing','正在提交微信',NOW(6)+INTERVAL 24 HOUR,NOW(6),NOW(6))`,
			id, actor.TenantID, actor.AccountID, actor.Platform, actor.SessionVersion, d.Kind, d.subject(), key[:], payload)
		return e
	})
	if database.IsDuplicateKey(err, "uk_mp_registration_active_subject") {
		var other int64
		err = tx.QueryRowContext(ctx, `SELECT id FROM mp_registration_attempt WHERE active_subject=? AND tenant_id=?`, key[:], actor.TenantID).Scan(&other)
		if errors.Is(err, sql.ErrNoRows) {
			return 0, nil, fmt.Errorf("%w：已有注册任务，请联系平台核实", ErrConflict)
		}
		return 0, &Conflict{Kind: "active", AttemptID: other, OwnAttempt: true}, err
	}
	if err != nil {
		return 0, nil, err
	}
	return id, nil, tx.Commit()
}

// A late create response or refresh must not replace a result already delivered by WeChat.
func (r *Repository) updateProgress(ctx context.Context, id int64, from, to Status, msg, payload, by string) error {
	_, err := r.db.ExecContext(ctx, `UPDATE mp_registration_attempt SET status=?,message=?,direct_data=COALESCE(NULLIF(?,''),direct_data),
 updated_at=NOW(6),events=JSON_ARRAY_APPEND(COALESCE(events,JSON_ARRAY()),'$',CAST(? AS JSON))
 WHERE id=? AND kind<>'official' AND status=? AND registration_appid='' AND resolution IS NULL
 AND (status<>? OR message<>? OR ?<>'')`, to, msg, payload, eventJSON(by, msg), id, from, to, msg, payload)
	return err
}

func (r *Repository) reserveQuery(ctx context.Context, id int64) error {
	res, err := r.db.ExecContext(ctx, `UPDATE mp_registration_attempt SET checked_at=NOW(6)
 WHERE id=? AND (checked_at IS NULL OR checked_at<=NOW(6)-INTERVAL 15 SECOND)
 AND status IN ('processing','unknown','awaiting_confirmation') AND registration_appid=''`, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return fmt.Errorf("%w：请稍后再刷新", ErrNotReady)
	}
	return err
}
