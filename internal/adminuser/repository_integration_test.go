//go:build integration

package adminuser_test

import (
	"context"
	"errors"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func TestAdminRoleDefaultsAndOwnerUnique(t *testing.T) {
	db := testdb.Open(t)
	ctx := context.Background()
	users := adminuser.NewRepository(db, testdb.IDGen(t, db, "admin_user"))
	created := make([]*adminuser.User, 0, 2)
	for _, name := range []string{"test-role-owner", "test-role-delegate"} {
		user, err := users.Create(ctx, name, "unused")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM admin_user WHERE id=?", user.ID) })
		stored, err := users.GetByID(ctx, user.ID)
		if err != nil || user.Role != adminuser.RoleAdmin || stored.Role != adminuser.RoleAdmin {
			t.Fatalf("default role = %v, stored user = %v, err = %v", user.Role, stored, err)
		}
		created = append(created, user)
	}
	testdb.Exec(t, db, "UPDATE admin_user SET role='owner' WHERE id=?", created[0].ID)
	_, err := db.ExecContext(ctx, "UPDATE admin_user SET role='owner' WHERE id=?", created[1].ID)
	if !database.IsDuplicateKey(err, "uk_admin_user_owner") {
		t.Fatalf("second owner error = %v", err)
	}
}

func TestCannotDisableOwner(t *testing.T) {
	db := testdb.Open(t)
	ctx := context.Background()
	users := adminuser.NewRepository(db, testdb.IDGen(t, db, "admin_user"))
	owner, err := users.Create(ctx, "test-disable-owner", "unused")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM admin_user WHERE id=?", owner.ID) })
	testdb.Exec(t, db, "UPDATE admin_user SET role='owner' WHERE id=?", owner.ID)
	status := 0
	if _, err := users.Update(ctx, owner.ID, &status, ""); !errors.Is(err, adminuser.ErrCannotDisable) {
		t.Fatalf("disable owner error = %v", err)
	}
	current, err := users.GetByID(ctx, owner.ID)
	if err != nil || current.Status != 1 || current.SessionVersion != 0 {
		t.Fatalf("disable changed owner state: %v", err)
	}
}
