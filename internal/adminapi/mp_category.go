package adminapi

import (
	"io"
	"net/http"
	"path"
	"strings"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/upstreamerr"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func (a *API) categoryRoutes(member tenantperm.Key) []AuthorizerRoute {
	return []AuthorizerRoute{
		{"GET", "/categories", member, a.mpCategories},
		{"GET", "/categories/options", member, a.mpCategories},
		{"GET", "/categories/audit", member, a.mpCategories},
		{"POST", "/categories/add", tenantperm.MPCategoryManage, a.mpCategoryWrite},
		{"POST", "/categories/modify", tenantperm.MPCategoryManage, a.mpCategoryWrite},
		{"POST", "/categories/delete", tenantperm.MPCategoryManage, a.mpCategoryWrite},
		{"POST", "/categories/file", tenantperm.MPCategoryManage, a.mpCategoryWrite},
	}
}

func (a *API) mpCategories(c *gin.Context) {
	svc, id, ok := a.mpService(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	var out any
	var err error
	switch path.Base(c.FullPath()) {
	case "options":
		out, err = svc.CategoryOptions(ctx, id)
	case "audit":
		out, err = svc.AuditCategories(ctx, id)
	default:
		out, err = svc.Categories(ctx, id)
	}
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	httpx.OK(c, out)
}

func (a *API) mpCategoryWrite(c *gin.Context) {
	svc, id, ok := a.mpService(c)
	if !ok {
		return
	}
	if a.recheckOwnership != nil && c.GetHeader("X-Workspace-Request") != "1" {
		httpx.ErrorL(c, http.StatusBadRequest, "请从工作台提交类目操作")
		return
	}
	action := path.Base(c.FullPath())
	if action == "file" {
		a.uploadCategoryFile(c, svc, id)
		return
	}
	var in wxopen.CategoryInput
	if c.ShouldBindJSON(&in) != nil || in.First <= 0 || in.Second <= 0 {
		httpx.ErrorL(c, http.StatusBadRequest, "请选择一级和二级类目")
		return
	}
	if action == "modify" && len(in.Certificates) == 0 {
		httpx.ErrorL(c, http.StatusBadRequest, "请补充资质后再提交")
		return
	}
	for _, cert := range in.Certificates {
		if strings.TrimSpace(cert.Key) == "" || strings.TrimSpace(cert.Value) == "" {
			httpx.ErrorL(c, http.StatusBadRequest, "请填写资质名称并上传图片")
			return
		}
	}
	if !a.allowAuthorizerWrite(c) {
		return
	}
	oplog.SetDetail(c, map[string]any{"action": action, "first": in.First, "second": in.Second})
	if err := svc.ChangeCategory(c.Request.Context(), id, action, in); err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	httpx.OK(c, nil)
}

func (a *API) uploadCategoryFile(c *gin.Context, svc MPDevService, id string) {
	const maxSize = 2 << 20
	const message = "请选择不超过 2 MB 的 JPG、PNG 或 GIF 图片"
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxSize+8192)
	file, header, err := c.Request.FormFile("file")
	if err != nil {
		httpx.ErrorL(c, http.StatusBadRequest, message)
		return
	}
	defer file.Close() //nolint:errcheck // 只读文件
	var head [512]byte
	n, err := io.ReadFull(file, head[:])
	if (err != nil && err != io.ErrUnexpectedEOF) || header.Size > maxSize {
		httpx.ErrorL(c, http.StatusBadRequest, message)
		return
	}
	ext := map[string]string{"image/jpeg": "jpg", "image/png": "png", "image/gif": "gif"}[http.DetectContentType(head[:n])]
	if ext == "" {
		httpx.ErrorL(c, http.StatusBadRequest, message)
		return
	}
	if !a.allowAuthorizerWrite(c) {
		return
	}
	media, err := svc.UploadCategoryFile(c.Request.Context(), id, "certificate."+ext, io.NewSectionReader(file, 0, header.Size))
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	httpx.OK(c, gin.H{"media_id": media})
}
