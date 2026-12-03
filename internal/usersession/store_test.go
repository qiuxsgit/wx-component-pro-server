package usersession_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
)

func TestSessionRevocation(t *testing.T) {
	ctx := context.Background()
	mc := cache.NewLocal()
	s := usersession.NewStore(mc)
	create := func(accountID int64) string {
		t.Helper()
		id, err := s.Create(ctx, accountID, 0, "saved-hash")
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	const accountID = int64(9007199254740993)
	first, second, third := create(accountID), create(accountID), create(accountID)
	other := create(2)
	if !usersession.MatchesCredential(first, "saved-hash") || usersession.MatchesCredential(first, "updated-hash") {
		t.Fatal("session ID did not bind to the credential version")
	}

	if value, ok, err := mc.Get(ctx, "wxcp:usess:"+first); err != nil || !ok || value != "9007199254740993" {
		t.Fatalf("stored account ID = %q, hit=%v err=%v", value, ok, err)
	}
	if got, version, err := s.Resolve(ctx, second); err != nil || got != accountID || version != 0 {
		t.Fatalf("Resolve() = %d, %v", got, err)
	}
	if err := s.Destroy(ctx, first); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Resolve(ctx, first); !errors.Is(err, usersession.ErrNoSession) {
		t.Fatalf("Resolve() after Destroy = %v", err)
	}
	if err := s.DestroyVersion(ctx, accountID, 0); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{second, third} {
		if _, _, err := s.Resolve(ctx, id); !errors.Is(err, usersession.ErrNoSession) {
			t.Fatalf("Resolve() after DestroyAll = %v", err)
		}
	}
	if got, _, err := s.Resolve(ctx, other); err != nil || got != 2 {
		t.Fatalf("other account Resolve() = %d, %v", got, err)
	}
}

func TestCookie(t *testing.T) {
	s := usersession.NewStore(cache.NewLocal())
	for _, tc := range []struct {
		name   string
		value  string
		maxAge int
		set    func(*gin.Context)
	}{
		{"set", "session-id", 7 * 24 * 60 * 60, func(c *gin.Context) { s.SetCookie(c, "session-id") }},
		{"clear", "", -1, s.ClearCookie},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			tc.set(c)
			cookies := rec.Result().Cookies()
			if len(cookies) != 1 {
				t.Fatalf("cookies = %v", cookies)
			}
			cookie := cookies[0]
			if cookie.Name != "wxcp_user_session" || cookie.Value != tc.value || cookie.MaxAge != tc.maxAge ||
				cookie.Path != "/" || !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteLaxMode {
				t.Fatalf("unexpected cookie: %v", cookie)
			}
		})
	}
}
