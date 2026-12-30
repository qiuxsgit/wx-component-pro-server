package main

import (
	"bytes"
	"context"
	"database/sql"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
)

func activateKeyPolicies(raw []byte) bool {
	for line := range bytes.Lines(raw) {
		if bytes.Equal(bytes.TrimSpace(line), []byte("-- Activate access key policies.")) {
			return true
		}
	}
	return false
}

func migrateKeyPolicies(ctx context.Context, db *sql.DB) error {
	return tenant.MigrateKeyPolicies(ctx, db, grantMigrationIDs)
}
