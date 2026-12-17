package mpdev_test

import (
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func TestCategoryPermissions(t *testing.T) {
	profiles := &fakeProfiles{accountType: 2, funcIDs: []int{18}}
	svc := mpdev.NewService(mpdev.Deps{Profiles: profiles, AuthToken: fakeAuthToken{value: "auth-token"}, Wx: &fakeWx{}, Logger: discardLogger()})
	_, err := svc.Categories(t.Context(), "wx")
	mustErrIs(t, err, mpdev.ErrCategoryPermission)
	_, err = svc.AuditCategories(t.Context(), "wx")
	if err != nil {
		t.Fatal(err)
	}
	profiles.funcIDs = []int{30}
	_, err = svc.AuditCategories(t.Context(), "wx")
	mustErrIs(t, err, mpdev.ErrAuditCategoryPermission)
	if err = svc.ChangeCategory(t.Context(), "wx", "add", wxopen.CategoryInput{First: 1, Second: 2}); err != nil {
		t.Fatal(err)
	}
	profiles.accountType = 1
	_, err = svc.CategoryOptions(t.Context(), "wx")
	mustErrIs(t, err, mpdev.ErrNotMiniProgram)
}
