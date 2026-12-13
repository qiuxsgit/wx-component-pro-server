package platformsetting

import (
	"context"
	"errors"
	"net/netip"
	"testing"
)

type platformOriginResolver map[string][]netip.Addr

func (r platformOriginResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	ips, ok := r[host]
	if !ok {
		return nil, errors.New("host not found")
	}
	return ips, nil
}

func TestPlatformOrigin(t *testing.T) {
	resolver := platformOriginResolver{
		"example.com":     {netip.MustParseAddr("93.184.216.34")},
		"private.example": {netip.MustParseAddr("10.0.0.8")},
	}
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "http removes trailing slash", input: "http://example.com/", want: "http://example.com"},
		{name: "https remains https", input: "https://example.com", want: "https://example.com"},
		{name: "empty clears", input: "", want: ""},
		{name: "path rejected", input: "https://example.com/app", wantErr: true},
		{name: "userinfo rejected", input: "https://user@example.com", wantErr: true},
		{name: "query rejected", input: "https://example.com?x=1", wantErr: true},
		{name: "fragment rejected", input: "https://example.com#fragment", wantErr: true},
		{name: "invalid port rejected", input: "https://example.com:bad", wantErr: true},
		{name: "private address rejected", input: "https://private.example", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := normalizePlatformBaseURL(ctx, tc.input, platformOriginResolver(resolver))
			if tc.wantErr {
				if !errors.Is(err, ErrInvalid) {
					t.Fatalf("normalizePlatformBaseURL() error = %v, want ErrInvalid", err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("normalizePlatformBaseURL() = %q, %v, want %q", got, err, tc.want)
			}
		})
	}
}

func TestToAPIsCallbackURL(t *testing.T) {
	for _, tc := range []struct {
		origin     string
		configured bool
		want       string
	}{
		{origin: "https://example.com", configured: true, want: "https://example.com/callback/toapis"},
		{origin: "https://EXAMPLE.com/", configured: true, want: "https://example.com/callback/toapis"},
		{origin: "http://example.com", configured: true},
		{origin: "https://example.com/path", configured: true},
		{origin: "https://user@example.com", configured: true},
		{origin: "https://example.com?x=1", configured: true},
		{origin: "https://example.com#fragment", configured: true},
		{origin: "https://example.com", configured: false},
	} {
		if got := ToAPIsCallbackURL(tc.origin, tc.configured); got != tc.want {
			t.Errorf("ToAPIsCallbackURL(%q, %t) = %q, want %q", tc.origin, tc.configured, got, tc.want)
		}
	}
}

func TestPlatformBaseURLValueIsProductionShape(t *testing.T) {
	got, err := normalizePlatformBaseURL(context.Background(), "https://EXAMPLE.com/", platformOriginResolver{
		"example.com": {netip.MustParseAddr("93.184.216.34")},
	})
	if err != nil || got != "https://example.com" {
		t.Fatalf("normalized production value = %q, %v", got, err)
	}
}
