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

func TestRejectInvalidIcon(t *testing.T) {
	for _, data := range [][]byte{[]byte("fake"), []byte("<svg/>"), make([]byte, 513<<10)} {
		if _, err := iconFormat(data); err != ErrIcon {
			t.Fatal(err)
		}
	}
}

func TestProjectIconUpdateField(t *testing.T) {
	var keep, clear Project
	if err := json.Unmarshal([]byte(`{"name":"更新"}`), &keep); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"icon_image":""}`), &clear); err != nil {
		t.Fatal(err)
	}
	if keep.IconImage != nil || clear.IconImage == nil || len(clear.IconImage) != 0 {
		t.Fatal("omission and removal must be distinct")
	}
}
