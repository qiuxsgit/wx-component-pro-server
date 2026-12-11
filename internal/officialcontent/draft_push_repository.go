package officialcontent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
)

const pushColumns = "id,draft_version,media_id,state,started_at,articles,baseline"

func scanPush(row jobScanner) (pushAttempt, error) {
	var attempt pushAttempt
	var articles, baseline []byte
	err := row.Scan(&attempt.ID, &attempt.Version, &attempt.MediaID, &attempt.State, &attempt.StartedAt, &articles, &baseline)
	if errors.Is(err, sql.ErrNoRows) {
		return attempt, ErrNotFound
	}
	if err != nil {
		return attempt, err
	}
	if err := json.Unmarshal(articles, &attempt.Articles); err != nil {
		return attempt, err
	}
	return attempt, json.Unmarshal(baseline, &attempt.Baseline)
}

func (r *Repository) latestPlatformPush(ctx context.Context, scope Scope, id int64) (pushAttempt, error) {
	return scanPush(r.db.QueryRowContext(ctx, "SELECT "+pushColumns+
		" FROM official_draft_push WHERE tenant_id=? AND appid=? AND draft_id=? ORDER BY started_at DESC,id DESC LIMIT 1", scope.TenantID, scope.AppID, id))
}

func (r *Repository) lastPushForMedia(ctx context.Context, scope Scope, id int64, mediaID string) (pushAttempt, error) {
	return scanPush(r.db.QueryRowContext(ctx, "SELECT "+pushColumns+
		" FROM official_draft_push WHERE tenant_id=? AND appid=? AND draft_id=? AND media_id=? ORDER BY started_at DESC,id DESC LIMIT 1",
		scope.TenantID, scope.AppID, id, mediaID))
}

func (r *Repository) startPush(ctx context.Context, scope Scope, id int64, attempt *pushAttempt) error {
	articles, err := json.Marshal(attempt.Articles)
	if err != nil {
		return err
	}
	baseline, err := json.Marshal(attempt.Baseline)
	if err != nil {
		return err
	}
	return r.ids.Insert(ctx, "official_draft_push", func(next int64) error {
		tx, err := r.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback() //nolint:errcheck // No-op after commit.
		attempt.ID = next
		_, err = tx.ExecContext(ctx, `INSERT INTO official_draft_push (id,tenant_id,appid,draft_id,draft_version,media_id,state,started_at,articles,baseline)
			VALUES (?,?,?,?,?,?,?,?,?,?)`, next, scope.TenantID, scope.AppID, id, attempt.Version, attempt.MediaID, attempt.State,
			attempt.StartedAt, articles, baseline)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE official_platform_draft SET wechat_state='pushing', push_error='', failed_article_id=''
			WHERE tenant_id=? AND appid=? AND id=?`, scope.TenantID, scope.AppID, id)
		if err != nil {
			return err
		}
		return tx.Commit()
	})
}

func (r *Repository) setPushState(ctx context.Context, scope Scope, id int64, state, message, articleID string) (PlatformDraft, error) {
	_, err := r.db.ExecContext(ctx, `UPDATE official_platform_draft SET wechat_state=?,push_error=?,failed_article_id=?
		WHERE tenant_id=? AND appid=? AND id=?`, state, message, articleID, scope.TenantID, scope.AppID, id)
	if err != nil {
		return PlatformDraft{}, err
	}
	return r.platformDraft(ctx, scope, id)
}

func (r *Repository) insertPlatformMediaLink(ctx context.Context, tx *sql.Tx, scope Scope, id int64, mediaID string) error {
	err := r.ids.Insert(ctx, "official_draft_push_link", func(next int64) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO official_draft_push_link (id,appid,media_id,tenant_id,draft_id) VALUES (?,?,?,?,?)
			ON DUPLICATE KEY UPDATE draft_id=draft_id`, next, scope.AppID, mediaID, scope.TenantID, id)
		return err
	})
	if err != nil {
		return err
	}
	var owner, linked int64
	err = tx.QueryRowContext(ctx, "SELECT tenant_id,draft_id FROM official_draft_push_link WHERE appid=? AND media_id=?", scope.AppID, mediaID).Scan(&owner, &linked)
	if err == nil && (owner != scope.TenantID || linked != id) {
		return ErrDraftBusy
	}
	return err
}

func (r *Repository) attachPushMedia(ctx context.Context, scope Scope, id int64, attempt pushAttempt) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // No-op after commit.
	if err := r.insertPlatformMediaLink(ctx, tx, scope, id, attempt.MediaID); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE official_draft_push SET media_id=? WHERE id=?", attempt.MediaID, attempt.ID)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (r *Repository) finishPlatformPush(ctx context.Context, scope Scope, id int64, attempt pushAttempt, state, message, articleID string) (PlatformDraft, error) {
	baseline, err := json.Marshal(attempt.Baseline)
	if err != nil {
		return PlatformDraft{}, err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return PlatformDraft{}, err
	}
	defer tx.Rollback() //nolint:errcheck // No-op after commit.
	_, err = tx.ExecContext(ctx, "UPDATE official_draft_push SET state=?,media_id=?,baseline=? WHERE id=?",
		state, attempt.MediaID, baseline, attempt.ID)
	if err != nil {
		return PlatformDraft{}, err
	}
	if state == "pushed" {
		if err := r.insertPlatformMediaLink(ctx, tx, scope, id, attempt.MediaID); err != nil {
			return PlatformDraft{}, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE official_platform_draft SET pushed_version=?,pushed_at=CURRENT_TIMESTAMP(3),
			wechat_media_id=?,wechat_revision=?,wechat_state='pushed',push_error='',failed_article_id=''
			WHERE tenant_id=? AND appid=? AND id=?`, attempt.Version, attempt.MediaID, revision(attempt.Baseline), scope.TenantID, scope.AppID, id)
	} else {
		if state == "abandoned" {
			state = "unconfirmed"
		}
		_, err = tx.ExecContext(ctx, `UPDATE official_platform_draft SET wechat_state=?,push_error=?,failed_article_id=?
			WHERE tenant_id=? AND appid=? AND id=?`, state, message, articleID, scope.TenantID, scope.AppID, id)
	}
	if err != nil {
		return PlatformDraft{}, err
	}
	if err := tx.Commit(); err != nil {
		return PlatformDraft{}, err
	}
	return r.platformDraft(ctx, scope, id)
}

func (r *Repository) platformAssetMapping(ctx context.Context, appID string, asset DraftAsset, articleID string) (string, error) {
	var media string
	err := r.db.QueryRowContext(ctx, `SELECT media_value FROM official_draft_media
		WHERE appid=? AND gfs_origin=? AND gfs_file_id=? AND article_id=?`, appID, asset.GFSOrigin, asset.GFSFileID, articleID).Scan(&media)
	return media, err
}

func (r *Repository) savePlatformBodyMapping(ctx context.Context, appID string, asset DraftAsset, media string) error {
	return r.ids.Insert(ctx, "official_draft_media", func(id int64) error {
		_, err := r.db.ExecContext(ctx, `INSERT INTO official_draft_media (id,appid,gfs_origin,gfs_file_id,article_id,media_value)
			VALUES (?,?,?,?,'',?)`, id, appID, asset.GFSOrigin, asset.GFSFileID, media)
		return err
	})
}

type platformCoverUpload struct {
	GFSOrigin string `json:"gfs_origin"`
	GFSFileID int64  `json:"gfs_file_id"`
	MediaID   string `json:"media_id"`
}

func (r *Repository) platformCoverUpload(ctx context.Context, scope Scope, draftID int64, articleID string) (platformCoverUpload, error) {
	var upload platformCoverUpload
	var raw []byte
	err := r.db.QueryRowContext(ctx, `SELECT JSON_EXTRACT(cover_uploads, ?) FROM official_platform_draft
		WHERE tenant_id=? AND appid=? AND id=?`, `$."`+articleID+`"`, scope.TenantID, scope.AppID, draftID).Scan(&raw)
	if err != nil || len(raw) == 0 {
		return upload, err
	}
	return upload, json.Unmarshal(raw, &upload)
}

func (r *Repository) savePlatformCoverUpload(ctx context.Context, scope Scope, draftID int64, articleID string, asset DraftAsset, mediaID string) error {
	_, err := r.db.ExecContext(ctx, `UPDATE official_platform_draft
		SET cover_uploads=JSON_SET(COALESCE(cover_uploads, JSON_OBJECT()), ?,
			JSON_OBJECT('gfs_origin', ?, 'gfs_file_id', ?, 'media_id', ?))
		WHERE tenant_id=? AND appid=? AND id=?
			AND JSON_CONTAINS(articles, JSON_OBJECT('id', ?, 'cover_asset_id', ?))`,
		`$."`+articleID+`"`, asset.GFSOrigin, asset.GFSFileID, mediaID, scope.TenantID, scope.AppID, draftID, articleID, strconv.FormatInt(asset.ID, 10))
	return err
}

func (s *Service) PlatformDraftLink(ctx context.Context, scope Scope, mediaID string) (int64, error) {
	if s.Jobs == nil {
		return 0, nil
	}
	var id int64
	err := s.Jobs.db.QueryRowContext(ctx, `SELECT draft_id FROM official_draft_push_link
		WHERE tenant_id=? AND appid=? AND media_id=?`, scope.TenantID, scope.AppID, mediaID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}
