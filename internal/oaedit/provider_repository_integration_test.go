//go:build integration

package oaedit

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/secretbox"
)

func TestProviderWebhookSecretLifecycle(t *testing.T) {
	db := testdb.Open(t)
	ctx := t.Context()
	box, err := secretbox.New(strings.Repeat("02", 32))
	if err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"data":[]}`)
	}))
	t.Cleanup(upstream.Close)
	repo := NewModelRepository(db, testdb.IDGen(t, db, "oa_ai_provider"), box, upstream.URL, nil, "")
	platform := "toapis"
	firstSecret := "first-secret"
	first, err := repo.SaveProvider(ctx, 0, ProviderInput{Name: "ToAPIs secret lifecycle", BaseURL: upstream.URL + "/v1", Protocol: openAIProtocol, APIKey: "api-key", Platform: &platform, WebhookSecret: &firstSecret})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testdb.Exec(t, db, `DELETE FROM oa_ai_provider WHERE id=?`, first.ID) })
	if !first.WebhookSecretConfigured || first.Platform != "toapis" {
		t.Fatalf("created provider = %+v", first)
	}
	second, err := repo.SaveProvider(ctx, first.ID, ProviderInput{Name: first.Name, BaseURL: first.BaseURL, Protocol: openAIProtocol, Platform: &platform})
	if err != nil {
		t.Fatal(err)
	}
	if !second.WebhookSecretConfigured {
		t.Fatal("empty webhook secret did not preserve current secret")
	}
	rotatedSecret := "rotated-secret"
	third, err := repo.SaveProvider(ctx, first.ID, ProviderInput{Name: first.Name, BaseURL: first.BaseURL, Protocol: openAIProtocol, Platform: &platform, WebhookSecret: &rotatedSecret})
	if err != nil {
		t.Fatal(err)
	}
	if !third.WebhookSecretConfigured {
		t.Fatal("rotated webhook secret was not configured")
	}
	var previousUntil time.Time
	if err := db.QueryRowContext(ctx, `SELECT webhook_previous_until FROM oa_ai_provider WHERE id=?`, first.ID).Scan(&previousUntil); err != nil {
		t.Fatal(err)
	}
	if previousUntil.Before(time.Now().Add(23 * time.Hour)) {
		t.Fatalf("rotation previous expiry = %v, want about 24 hours", previousUntil)
	}
	if _, err := repo.SaveProvider(ctx, first.ID, ProviderInput{Name: first.Name, BaseURL: first.BaseURL, Protocol: openAIProtocol, Platform: &platform}); err != nil {
		t.Fatal(err)
	}
	var preservedUntil time.Time
	if err := db.QueryRowContext(ctx, `SELECT webhook_previous_until FROM oa_ai_provider WHERE id=?`, first.ID).Scan(&preservedUntil); err != nil {
		t.Fatal(err)
	}
	if !preservedUntil.Equal(previousUntil) {
		t.Fatalf("omitted secret changed previous expiry from %v to %v", previousUntil, preservedUntil)
	}
	cleared, err := repo.SaveProvider(ctx, first.ID, ProviderInput{Name: first.Name, BaseURL: first.BaseURL, Protocol: openAIProtocol, Platform: &platform, ClearWebhookSecret: true})
	if err != nil {
		t.Fatal(err)
	}
	if cleared.WebhookSecretConfigured {
		t.Fatal("cleared webhook secret remains configured")
	}
	plainPlatform := ""
	plain, err := repo.SaveProvider(ctx, first.ID, ProviderInput{Name: first.Name, BaseURL: first.BaseURL, Protocol: openAIProtocol, Platform: &plainPlatform})
	if err != nil {
		t.Fatal(err)
	}
	if plain.Platform != "" || plain.WebhookSecretConfigured {
		t.Fatalf("switching to ordinary platform retained ToAPIs secret: %+v", plain)
	}
}

func TestOrdinaryProviderDiscardsWebhookSecret(t *testing.T) {
	db := testdb.Open(t)
	ctx := t.Context()
	box, err := secretbox.New(strings.Repeat("03", 32))
	if err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"data":[]}`)
	}))
	t.Cleanup(upstream.Close)
	repo := NewModelRepository(db, testdb.IDGen(t, db, "oa_ai_provider"), box, upstream.URL, nil, "")
	secret := "should-not-store"
	provider, err := repo.SaveProvider(ctx, 0, ProviderInput{Name: "ordinary webhook ignored", BaseURL: upstream.URL + "/v1", Protocol: openAIProtocol, APIKey: "api-key", WebhookSecret: &secret})
	if !errors.Is(err, ErrProviderInput) {
		t.Fatalf("ordinary provider with webhook secret error = %v, want ErrProviderInput", err)
	}
	if provider.ID != 0 {
		t.Fatalf("rejected provider received ID %d", provider.ID)
	}
	var count int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM oa_ai_provider WHERE name=?`, "ordinary webhook ignored").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("ordinary provider with webhook secret inserted %d row(s)", count)
	}
}
