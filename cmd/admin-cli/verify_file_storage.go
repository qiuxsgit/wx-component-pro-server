package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

// Draft HTML and article JSON keep business asset IDs across the migration.
func draftStorageIDs(raw []byte) ([]int64, error) {
	var articles []struct {
		Cover   string `json:"cover_asset_id"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(raw, &articles); err != nil {
		return nil, err
	}
	var ids []int64
	add := func(value string) error {
		id, err := strconv.ParseInt(value, 10, 64)
		if err != nil || id <= 0 {
			return errors.New("无效草稿资产 ID")
		}
		ids = append(ids, id)
		return nil
	}
	for _, a := range articles {
		if a.Cover != "" {
			if err := add(a.Cover); err != nil {
				return nil, err
			}
		}
		if !strings.Contains(a.Content, "data-draft-asset") {
			continue
		}
		z := html.NewTokenizer(strings.NewReader(a.Content))
		for k := z.Next(); k != html.ErrorToken; k = z.Next() {
			if k != html.StartTagToken && k != html.SelfClosingTagToken {
				continue
			}
			for _, attr := range z.Token().Attr {
				if attr.Key == "data-draft-asset" {
					if err := add(attr.Val); err != nil {
						return nil, err
					}
				}
			}
		}
	}
	return ids, nil
}

func (m *fileMigration) verifyOA(ctx context.Context) error {
	var invalid int64
	err := m.oa.QueryRowContext(ctx, `SELECT id FROM official_draft_media
 WHERE gfs_file_id IS NOT NULL AND (media_value='' OR appid='') LIMIT 1`).Scan(&invalid)
	if err == nil {
		return fmt.Errorf("official_draft_media id=%d 缺少微信回执或账号", invalid)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}

	rows, err := m.oa.QueryContext(ctx, "SELECT id,tenant_id,appid,articles FROM official_platform_draft")
	if err != nil {
		return err
	}
	defer rows.Close() //nolint:errcheck // read only
	count := 0
	for rows.Next() {
		var id, tid int64
		var app string
		var raw []byte
		if err := rows.Scan(&id, &tid, &app, &raw); err != nil {
			return err
		}
		refs, err := draftStorageIDs(raw)
		if err != nil {
			return fmt.Errorf("official_platform_draft id=%d: %w", id, err)
		}
		for _, ref := range refs {
			var found int
			err = m.oa.QueryRowContext(ctx, `SELECT 1 FROM official_draft_asset
 WHERE tenant_id=? AND appid=? AND id=? AND (gfs_file_id>0 OR file_id>0)`, tid, app, ref).Scan(&found)
			if err != nil {
				return fmt.Errorf("official_platform_draft id=%d 资产 %d 不可用: %w", id, ref, err)
			}
			count++
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(m.out, "draft_asset_links=%d\n", count)
	return m.verifyImageLinks(ctx)
}

func (m *fileMigration) verifyImageLinks(ctx context.Context) error {
	rows, err := m.oa.QueryContext(ctx, `SELECT l.id,l.job_id,l.tenant_id,l.appid,l.actor_id,COALESCE(a.gfs_file_id,0),COALESCE(a.gfs_origin,''),COALESCE(a.file_id,0)
 FROM official_image_link l LEFT JOIN official_draft_asset a ON a.id=l.asset_id AND a.tenant_id=l.tenant_id AND a.appid=l.appid
 WHERE l.asset_id>0 OR l.final_state='succeeded'`)
	if err != nil {
		return err
	}
	defer rows.Close() //nolint:errcheck // read only
	count := 0
	for rows.Next() {
		var id, job, tid, actor, oldID, fileID int64
		var app, origin string
		if err := rows.Scan(&id, &job, &tid, &app, &actor, &oldID, &origin, &fileID); err != nil {
			return err
		}
		var oldKey, oldOrigin, key string
		err = m.db.QueryRowContext(ctx, `SELECT COALESCE(result->>'$.File.id',''),COALESCE(result->>'$.File.origin',''),COALESCE(storage_result->>'$.File.id','')
 FROM image_job WHERE id=? AND tenant_id=? AND appid=? AND actor_id=?`, job, tid, app, actor).Scan(&oldKey, &oldOrigin, &key)
		if err != nil {
			return fmt.Errorf("official_image_link id=%d job=%d: %w", id, job, err)
		}
		if oldID > 0 {
			if oldKey != strconv.FormatInt(oldID, 10) || oldOrigin != origin {
				return fmt.Errorf("official_image_link id=%d 原生图与草稿资产不一致", id)
			}
		} else if fileID <= 0 || key != strconv.FormatInt(fileID, 10) {
			return fmt.Errorf("official_image_link id=%d 生图与资产关联缺失", id)
		}
		count++
	}
	_, _ = fmt.Fprintf(m.out, "image_links=%d\n", count)
	return rows.Err()
}
