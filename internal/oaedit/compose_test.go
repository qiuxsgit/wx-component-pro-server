package oaedit

import "testing"

func TestComposeImageRequestIsBounded(t *testing.T) {
	if got := composeField("abc", 2); got != "ab" {
		t.Fatalf("got %q", got)
	}
}
