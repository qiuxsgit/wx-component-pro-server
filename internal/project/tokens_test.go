package project

import "testing"

func TestTokenScope(t *testing.T) {
	k := Token{Grants: []string{"project.read"}, ProjectIDs: []string{"12"}}
	if !k.Allows(12, false) || k.Allows(12, true) || k.Allows(13, false) {
		t.Fatal(k)
	}
	k.Grants = append(k.Grants, "project.edit")
	if !k.Allows(12, true) || k.Allows(13, true) {
		t.Fatal(k)
	}
	k.All = true
	if !k.Allows(13, true) {
		t.Fatal(k)
	}
}
