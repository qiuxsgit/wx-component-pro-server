package adminapi

import (
	"errors"
	"net/http"
	"path"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
)

func (a *API) oaProfile(c *gin.Context) {
	svc, id, ok := a.mpService(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	if c.Request.Method == http.MethodGet {
		data, err := svc.OABasicInfo(ctx, id)
		if err != nil {
			profileError(c, err)
			return
		}
		httpx.OK(c, data)
		return
	}
	if a.recheckOwnership != nil && c.GetHeader("X-Workspace-Request") != "1" {
		httpx.ErrorL(c, 400, "请从工作台提交资料修改")
		return
	}
	action := path.Base(c.FullPath())
	oplog.SetDetail(c, map[string]any{"action": action})
	canWrite := func() bool { return a.allowAuthorizerWrite(c) }
	var err error
	switch action {
	case "avatar":
		_, _, images, ok := readProfileImages(c, action)
		if !ok || !canWrite() {
			return
		}
		err = svc.SetOAAvatar(ctx, id, images[0], canWrite)
	case "signature":
		text, ok := readProfileSignature(c)
		if !ok {
			return
		}
		err = svc.SetOASignature(ctx, id, text, canWrite)
	}
	if errors.Is(err, mpdev.ErrOAProfileWriteDenied) {
		return // 归属检查已返回错误。
	}
	if err != nil {
		profileError(c, err)
		return
	}
	httpx.OK(c, nil)
}
