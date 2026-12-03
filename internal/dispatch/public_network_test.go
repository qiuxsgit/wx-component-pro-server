package dispatch

import "testing"

func TestPublicSocketAddressPolicy(t *testing.T) {
	for _, tc := range []struct {
		address string
		allowed bool
	}{
		{"8.8.8.8:443", true},
		{"[2001:4860:4860::8888]:443", true},
		{"[::ffff:8.8.8.8]:443", true},
		{"[::ffff:192.168.1.1]:80", false},
		{"[fe80::1%lo0]:80", false},
		{"198.19.1.1:80", false},
		{"downstream.example:443", false},
	} {
		if err := checkPublicSocket("tcp", tc.address, nil); (err == nil) != tc.allowed {
			t.Errorf("socket %s allowed=%v, error=%v", tc.address, tc.allowed, err)
		}
	}
}
