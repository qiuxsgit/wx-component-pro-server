package project

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"unicode/utf8"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

type Profile struct {
	ProjectID     int64  `json:"project_id,string"`
	Version       int    `json:"version"`
	Positioning   string `json:"positioning"`
	TargetUsers   string `json:"target_users"`
	CoreFeatures  string `json:"core_features"`
	SellingPoints string `json:"selling_points"`
	BrandTone     string `json:"brand_tone"`
	Precautions   string `json:"precautions"`
}

func (p Profile) NonEmpty() map[string]string {
	fields := map[string]string{
		"positioning": p.Positioning, "target_users": p.TargetUsers, "core_features": p.CoreFeatures,
		"selling_points": p.SellingPoints, "brand_tone": p.BrandTone, "precautions": p.Precautions,
	}
	maps.DeleteFunc(fields, func(_ string, text string) bool { return text == "" })
	return fields
}

var ProfileFields = []string{"positioning", "target_users", "core_features", "selling_points", "brand_tone", "precautions"}

func validProfileUpdate(version int, changes map[string]string) bool {
	if version <= 0 || len(changes) == 0 {
		return false
	}
	for key, text := range changes {
		if !slices.Contains(ProfileFields, key) || utf8.RuneCountInString(text) > 4000 {
			return false
		}
	}
	return true
}

// ParseProfileUpdate preserves explicit clears and rejects null before decoding it as a string.
func ParseProfileUpdate(fields map[string]json.RawMessage) (int, map[string]string, error) {
	var version int
	if json.Unmarshal(fields["version"], &version) != nil {
		return 0, nil, ErrInput
	}
	changes := make(map[string]string)
	for k, v := range fields {
		if k == "version" {
			continue
		}
		var text *string
		if json.Unmarshal(v, &text) != nil || text == nil {
			return 0, nil, ErrInput
		}
		changes[k] = *text
	}
	if !validProfileUpdate(version, changes) {
		return 0, nil, ErrInput
	}
	return version, changes, nil
}

func (s *Store) ReadProfile(ctx context.Context, a Actor, pid int64) (Profile, error) {
	var p Profile
	var data []byte
	err := s.DB.QueryRowContext(ctx, `SELECT p.id,p.version,p.profile FROM workspace_project p
 WHERE p.id=? AND p.tenant_id=? AND EXISTS(SELECT 1`+actorSQL+allowedSQL+assignedSQL+`)`,
		pid, a.TenantID, a.TenantID, a.UserID, tenantperm.ProjectRead).Scan(&p.ProjectID, &p.Version, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return Profile{}, tenant.ErrForbidden
	}
	if err == nil && data != nil {
		err = json.Unmarshal(data, &p)
	}
	return p, err
}

func (s *Store) UpdateProfile(ctx context.Context, a Actor, pid int64, version int, changes map[string]string) (int, error) {
	if pid <= 0 || !validProfileUpdate(version, changes) {
		return 0, ErrInput
	}
	// JSON merge patch removes keys whose values are null.
	patch := make(map[string]any, len(changes))
	for k, text := range changes {
		if text == "" {
			patch[k] = nil
		} else {
			patch[k] = text
		}
	}
	data, err := json.Marshal(patch)
	if err != nil {
		return 0, err
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() //nolint:errcheck // committed on success
	var one int
	err = tx.QueryRowContext(ctx, "SELECT 1"+actorSQL+allowedSQL+" FOR UPDATE", a.TenantID, a.UserID, tenantperm.ProjectRead).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, tenant.ErrForbidden
	}
	if err != nil {
		return 0, err
	}
	if err = check(ctx, tx, a, pid, tenantperm.ProjectEdit); err != nil {
		return 0, err
	}
	err = changed(tx.ExecContext(ctx, `UPDATE workspace_project SET profile=JSON_MERGE_PATCH(COALESCE(profile, JSON_OBJECT()), ?),
 version=version+1,updated_at=NOW(6) WHERE id=? AND tenant_id=? AND version=?`, string(data), pid, a.TenantID, version))
	if err != nil {
		return 0, err
	}
	if s.AuditWrite != nil {
		if err = s.AuditWrite(ctx, tx); err != nil {
			return 0, err
		}
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return version + 1, nil
}
