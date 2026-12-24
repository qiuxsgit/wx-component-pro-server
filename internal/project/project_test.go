package project

import (
	"encoding/json"
	"testing"
)

func TestWithin(t *testing.T) {
	nodes := []Node{{ID: 1, Kind: "dir"}, {ID: 2, ParentID: 1, Kind: "dir"}, {ID: 3, ParentID: 2}, {ID: 4}}
	for _, tc := range []struct {
		root, id int64
		want     bool
	}{{1, 3, true}, {1, 1, true}, {2, 4, false}, {3, 1, false}, {1, 5, false}, {0, 4, true}} {
		if Within(nodes, tc.root, tc.id) != tc.want {
			t.Fatal(tc)
		}
	}
	if validParent(nodes, 1, 2) || validParent(nodes, 1, 3) || validParent(nodes, 1, 1) || validParent(nodes, 1, 8) {
		t.Fatal("invalid move")
	}
	nodes[1].ParentID = 0
	if Within(nodes, 1, 3) {
		t.Fatal("moved file still accessible")
	}
}
func TestNames(t *testing.T) {
	for _, s := range []string{"", ".", "..", "a/b", "a\\b", "a\nb", " foo"} {
		if validName(s) {
			t.Fatal(s)
		}
	}
	if !validName("项 目.md") {
		t.Fatal("valid name")
	}
}

func TestProjectIconUpdateField(t *testing.T) {
	var keep, clear Project
	if err := json.Unmarshal([]byte(`{"name":"更新"}`), &keep); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"icon_storage_id":"0"}`), &clear); err != nil {
		t.Fatal(err)
	}
	if keep.IconStorageID != nil || clear.IconStorageID == nil || *clear.IconStorageID != 0 {
		t.Fatal("omission and removal must be distinct")
	}
}

func TestUploadScopeAndBinding(t *testing.T) {
	a := Actor{TenantID: 1, UserID: 2}
	icon := uploadScope(a, 3, true, "")
	other := uploadScope(a, 4, true, "")
	image := uploadScope(a, 3, false, "abc.png")
	if icon.Owner == other.Owner || icon.Owner == image.Owner || icon.MaxBytes != 512<<10 || image.MaxBytes != 10<<20 || image.Dir != "wxcp-projects/3" {
		t.Fatal(icon, other, image)
	}
	if uploadScope(a, 3, false, "abc.jpg").Owner == image.Owner {
		t.Fatal("extension changed")
	}
	if uploadScope(Actor{1, 3}, 3, false, "abc.png").Owner == image.Owner {
		t.Fatal("user changed")
	}
	n := Node{Name: "a.png", Kind: "image", FileID: 42, Ticket: "upload"}
	if err := n.validate(); err != nil {
		t.Fatal(err)
	}
	n.Ticket = ""
	if n.validate() == nil {
		t.Fatal("accepted unconfirmed id")
	}
	n.Ticket = "upload"
	n.Kind = "dir"
	if n.validate() == nil {
		t.Fatal("bound file to directory")
	}
}
