//go:build integration

package setup_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/setup"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/systemconfig"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func initFixture(t *testing.T) (*sql.DB, *adminuser.Repository, *systemconfig.Repository, *setup.Repository) {
	t.Helper()
	db := testdb.Open(t)
	var n int
	if err := db.QueryRow("SELECT (SELECT COUNT(*) FROM admin_user) + (SELECT COUNT(*) FROM system_config WHERE singleton='X')").Scan(&n); err != nil || n != 0 {
		t.Fatalf("initialization tests need an empty test fixture: rows=%d, err=%v", n, err)
	}
	t.Cleanup(func() {
		testdb.Exec(t, db, "DELETE FROM system_config WHERE singleton='X'")
		testdb.Exec(t, db, "DELETE FROM admin_user WHERE username LIKE 'setup-test-%'")
	})
	ids := testdb.IDGen(t, db, "admin_user", "system_config")
	users := adminuser.NewRepository(db, ids)
	cfg := systemconfig.NewRepository(db, ids)
	return db, users, cfg, setup.NewRepository(db, users, cfg)
}

func initRow(t *testing.T) *systemconfig.Row {
	t.Helper()
	row, err := systemconfig.NewService(nil, newBox(t)).PrepareInit(validCred())
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func TestInitializeCreatesOnlyOneOwner(t *testing.T) {
	for _, same := range []bool{true, false} {
		name := "different usernames"
		if same {
			name = "same username"
		}
		t.Run(name, func(t *testing.T) {
			db, users, _, repo := initFixture(t)
			ctx := context.Background()
			names := []string{"setup-test-first", "setup-test-second"}
			if same {
				names[1] = names[0]
			}
			rows := []*systemconfig.Row{initRow(t), initRow(t)}
			origins := []string{"https://one.example.com", "https://two.example.com"}
			var previous string
			const readOrigin = "SELECT config_value FROM system_config WHERE config_key='wechat_callback_origin'"
			if err := db.QueryRow(readOrigin).Scan(&previous); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				testdb.Exec(t, db, "UPDATE system_config SET config_value=? WHERE config_key='wechat_callback_origin'", previous)
			})
			hashes := []string{"first-hash", "second-hash"}
			errs := make([]error, 2)
			start := make(chan struct{})
			done := make(chan int, 2)
			for i := range names {
				go func() {
					<-start
					errs[i] = repo.Initialize(ctx, names[i], hashes[i], rows[i], origins[i])
					done <- i
				}()
			}
			close(start)
			<-done
			<-done
			winner := 0
			if errs[0] != nil {
				winner = 1
			}
			if errs[winner] != nil || !errors.Is(errs[1-winner], systemconfig.ErrAlreadyInitialized) {
				t.Fatalf("concurrent initialization returned %v", errs)
			}
			var saved string
			if err := db.QueryRow(readOrigin).Scan(&saved); err != nil || saved != origins[winner] {
				t.Fatalf("winning callback origin = %q, err = %v", saved, err)
			}
			list, err := users.List(ctx)
			if err != nil || len(list) != 1 || list[0].Role != adminuser.RoleOwner || list[0].Username != names[winner] || list[0].PasswordHash != hashes[winner] {
				t.Fatalf("winning owner was not preserved: %v, list size=%d", err, len(list))
			}
		})
	}
}

type failingCounter struct{}

func (failingCounter) Incr(context.Context, string) (int64, error) {
	return 0, errors.New("test: cannot allocate admin ID")
}

func TestInitializeRollsBackConfigOnAccountFailure(t *testing.T) {
	db, _, cfg, repo := initFixture(t)
	ctx := context.Background()
	failing := setup.NewRepository(db, adminuser.NewRepository(db, idgen.New(failingCounter{}, 1, 1)), cfg)
	if err := failing.Initialize(ctx, "setup-test-owner", "hash", initRow(t), ""); err == nil {
		t.Fatal("initialization succeeded with a failing ID generator")
	}
	if _, err := cfg.Get(ctx); !errors.Is(err, systemconfig.ErrNotInitialized) {
		t.Fatalf("rolled-back config error = %v", err)
	}
	if err := repo.Initialize(ctx, "setup-test-owner", "hash", initRow(t), ""); err != nil {
		t.Fatal(err)
	}
}

func TestInitializeDisablesOtherLegacyAdmins(t *testing.T) {
	_, users, _, repo := initFixture(t)
	ctx := context.Background()
	owner, err := users.Create(ctx, "setup-test-owner", "old")
	if err != nil {
		t.Fatal(err)
	}
	other, err := users.Create(ctx, "setup-test-other", "old")
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Initialize(ctx, owner.Username, "new", initRow(t), ""); err != nil {
		t.Fatal(err)
	}
	current, err := users.GetByID(ctx, owner.ID)
	if err != nil || current.Role != adminuser.RoleOwner || current.Status != 1 || current.PasswordHash != "new" || current.SessionVersion != 1 {
		t.Fatalf("existing ID was not kept and upgraded: %v", err)
	}
	legacy, err := users.GetByID(ctx, other.ID)
	if err != nil || legacy.Status != 0 || legacy.Role != adminuser.RoleAdmin || legacy.SessionVersion != 1 {
		t.Fatalf("legacy account was not disabled: %v", err)
	}
}

func TestRecoverConfigKeepsAdminAccess(t *testing.T) {
	db, users, cfg, repo := initFixture(t)
	ctx := context.Background()
	owner, err := users.Create(ctx, "setup-test-owner", "old")
	if err != nil {
		t.Fatal(err)
	}
	other, err := users.Create(ctx, "setup-test-other", "other")
	if err != nil {
		t.Fatal(err)
	}
	testdb.Exec(t, db, "UPDATE admin_user SET role='owner' WHERE id=?", owner.ID)
	if err := repo.Initialize(ctx, other.Username, "new", initRow(t), ""); !errors.Is(err, adminuser.ErrOwnerRequired) {
		t.Fatalf("recovery using sub-admin error = %v", err)
	}
	if _, err := cfg.Get(ctx); !errors.Is(err, systemconfig.ErrNotInitialized) {
		t.Fatalf("failed recovery left config: %v", err)
	}
	if err := repo.Initialize(ctx, "SETUP-TEST-OWNER", "new", initRow(t), ""); err != nil {
		t.Fatal(err)
	}
	current, err := users.GetByID(ctx, owner.ID)
	if err != nil || current.Role != adminuser.RoleOwner || current.Status != 1 || current.PasswordHash != "new" || current.SessionVersion != 1 {
		t.Fatalf("owner recovery did not rotate password and sessions: %v", err)
	}
	child, err := users.GetByID(ctx, other.ID)
	if err != nil || child.Role != adminuser.RoleAdmin || child.Status != 1 || child.PasswordHash != "other" || child.SessionVersion != 0 {
		t.Fatalf("recovery changed sub-admin access: %v", err)
	}
}

func TestInitializeAndRecoverWithSystemSettings(t *testing.T) {
	db, _, cfg, repo := initFixture(t)
	ctx := context.Background()
	testdb.Exec(t, db, "INSERT INTO system_config (id, singleton, config_key, config_value, remark, created_at, updated_at) VALUES (-100, NULL, 'setup_test_key', 'kept', '', NOW(6), NOW(6))")
	t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM system_config WHERE config_key='setup_test_key'") })
	if _, err := cfg.Get(ctx); !errors.Is(err, systemconfig.ErrNotInitialized) {
		t.Fatalf("setting makes service appear initialized: %v", err)
	}
	if err := repo.Initialize(ctx, "setup-test-owner", "first-hash", initRow(t), ""); err != nil {
		t.Fatal(err)
	}
	testdb.Exec(t, db, "DELETE FROM system_config WHERE singleton='X'")
	if err := repo.Initialize(ctx, "setup-test-owner", "new-hash", initRow(t), ""); err != nil {
		t.Fatal(err)
	}
	var value string
	if err := db.QueryRow("SELECT config_value FROM system_config WHERE config_key='setup_test_key'").Scan(&value); err != nil || value != "kept" {
		t.Fatalf("setting after setup recovery = %q, %v", value, err)
	}
}
