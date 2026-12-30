package mpregistration

import (
	"strings"
	"testing"
)

func TestRegistrationIdentity(t *testing.T) {
	p := DirectInput{Kind: Personal, WXUser: "test_user"}
	if err := p.normalize(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(p.subject(), p.WXUser) {
		t.Fatal("unmasked subject")
	}
	enterprise := DirectInput{Kind: Enterprise, Code: "12345678-X", CodeType: 2, Name: "示例公司", LegalPersonaWechat: p.WXUser, LegalPersonaName: "示例"}
	if err := enterprise.normalize(); err != nil {
		t.Fatal(err)
	}
	if enterprise.key() == p.key() {
		t.Fatal("different methods must not share keys")
	}
	individual := enterprise
	individual.Name = "个体户" + individual.LegalPersonaName
	if strings.Contains(individual.subject(), individual.LegalPersonaName) {
		t.Fatal("unmasked owner name")
	}
	same := enterprise
	same.Code = "12345678x"
	same.LegalPersonaWechat = "other_user"
	if err := same.normalize(); err != nil || same.key() != enterprise.key() {
		t.Fatal("same enterprise should be serialized")
	}
	for _, bad := range []DirectInput{{Kind: Personal, WXUser: "13800000000"}, {Kind: Enterprise, WXUser: "person"}, {Kind: Official}} {
		if bad.normalize() == nil {
			t.Error("accepted invalid input")
		}
	}
}
func TestQueryAndNoticeStatusDiffer(t *testing.T) {
	if s, _ := personalProgress(0); s != Awaiting {
		t.Fatal(s)
	}
	if s, _ := personalProgress(12); s != Processing {
		t.Fatal(s)
	}
	if s, _ := personalProgress(1); s != Expired {
		t.Fatal(s)
	}
	if s, _ := personalProgress(999); s != Unknown {
		t.Fatal(s)
	}
	if s, _ := noticeProgress(0); s != Partial {
		t.Fatal(s)
	}
	if s, _ := noticeProgress(100003); s != Expired {
		t.Fatal(s)
	}
}
