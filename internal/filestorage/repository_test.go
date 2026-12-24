package filestorage

import (
	"errors"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/go-sql-driver/mysql"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
)

func localCache() *cache.Local { return cache.NewLocal() }

func mockRepo(t *testing.T) (*Repository, sqlmock.Sqlmock) {
	t.Helper()
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := m.ExpectationsWereMet(); err != nil {
			t.Error(err)
		}
		_ = db.Close()
	})
	box, err := secretbox.New(strings.Repeat("00", 32))
	if err != nil {
		t.Fatal(err)
	}
	mc := localCache()
	return New(db, box, idgen.New(mc, 1, 1), mc), m
}

func TestConfigCredentialScope(t *testing.T) {
	r, m := mockRepo(t)
	encrypted, err := r.box.Seal("secret")
	if err != nil {
		t.Fatal(err)
	}
	load := func() {
		m.ExpectQuery("SELECT provider, config_json, secret_ciphertext").WillReturnRows(sqlmock.NewRows([]string{"provider", "config_json", "secret_ciphertext"}).AddRow("gfs", `{"url":"https://files.example.com","app_id":"demo"}`, encrypted))
	}
	load()
	cfg, err := r.Config(t.Context())
	if err != nil || cfg.Secret != "" || !cfg.Configured || cfg.Provider != "gfs" {
		t.Fatalf("sanitized config: %+v, %v", cfg, err)
	}
	load()
	if _, err = r.Test(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	cfg.AppID = "other"
	load()
	if _, err = r.Test(t.Context(), cfg); !errors.Is(err, ErrInvalid) {
		t.Fatalf("secret reused under other app: %v", err)
	}
}

func TestRegisterReusesObject(t *testing.T) {
	r, m := mockRepo(t)
	origin := strings.Repeat("0", 64)
	m.ExpectQuery("SELECT id").WithArgs("gfs", origin, "42").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(99))
	f, err := r.Register(t.Context(), origin, "42", "", "", 0)
	if err != nil || f.ID != 99 {
		t.Fatalf("register: %+v %v", f, err)
	}
}

func TestRejectMalformedConfig(t *testing.T) {
	for _, c := range []Config{
		{Provider: "gfs", URL: "https://files.example.com#ignore", AppID: "demo", Secret: "app"},
		{Provider: "gfs", URL: "http://files.example.com", AppID: "demo", Secret: "app"},
		{Provider: "gfs", URL: "https://files.example.com", AppID: "demo", Secret: " "},
		{Provider: "oss", Bucket: "demo", Region: "cn-shanghai", Domain: "https://user@files.example.com", AccessKeyID: "key", Secret: "app"},
		{Provider: "oss", Bucket: "demo", Region: "cn-shanghai", Prefix: "../other", AccessKeyID: "key", Secret: "app"},
		{Provider: "oss", Bucket: "demo", Region: "cn-shanghai-internal", AccessKeyID: "key", Secret: "app"},
		{Provider: "oss", Bucket: "demo", Region: "cn-shanghai", Domain: "https://demo.oss-cn-shanghai-internal.aliyuncs.com.", AccessKeyID: "key", Secret: "app"},
		{Provider: "oss", Bucket: "demo", Region: "cn-shanghai", Domain: "https://demo.oss-cn-shanghai-internal.aliyuncs.com", AccessKeyID: "key", Secret: "app"},
	} {
		if _, err := New(nil, nil, nil, nil).Test(t.Context(), c); !errors.Is(err, ErrInvalid) {
			t.Errorf("expected invalid config for %q %q", c.URL, c.Domain)
		}
	}
}

func TestRegisterOnlyRetriesObjectConflicts(t *testing.T) {
	for _, idx := range []string{"uk_storage_object", "PRIMARY"} {
		t.Run(idx, func(t *testing.T) {
			r, m := mockRepo(t)
			m.ExpectQuery("SELECT id").WillReturnRows(sqlmock.NewRows([]string{"id"}))
			collision := &mysql.MySQLError{Number: 1062, Message: "Duplicate entry for key 'storage_file." + idx + "'"}
			m.ExpectExec("INSERT INTO storage_file").WillReturnError(collision)
			if idx == "uk_storage_object" {
				m.ExpectQuery("SELECT id").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(99))
			}
			file, err := r.Register(t.Context(), strings.Repeat("a", 64), "42", "", "", 0)
			if idx == "PRIMARY" {
				if !errors.Is(err, collision) {
					t.Fatalf("primary conflict hidden: %v", err)
				}
			} else if err != nil || file.ID != 99 {
				t.Fatalf("object not reused: %+v, %v", file, err)
			}
		})
	}
}
