package adminapi

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/filestorage"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
)

func storageError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, errPublicImageTicket):
		httpx.ErrorL(c, http.StatusConflict, errPublicImageTicket.Error())
	case errors.Is(err, filestorage.ErrNotConfigured):
		httpx.ErrorL(c, http.StatusServiceUnavailable, filestorage.ErrNotConfigured.Error())
	case errors.Is(err, filestorage.ErrInvalid), errors.Is(err, filestorage.ErrOrigin):
		httpx.ErrorL(c, http.StatusBadRequest, err.Error())
	default:
		httpx.ErrorL(c, http.StatusServiceUnavailable, filestorage.ErrUnavailable.Error())
	}
}

func (a *API) fileStorage(c *gin.Context) {
	cfg, err := a.d.Settings.Files.Config(c.Request.Context())
	if err != nil {
		storageError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	httpx.OK(c, cfg)
}

func (a *API) saveFileStorage(c *gin.Context) {
	var cfg filestorage.Config
	if c.ShouldBindJSON(&cfg) != nil {
		httpx.ErrorL(c, http.StatusBadRequest, "请提供文件存储配置")
		return
	}
	if err := a.d.Settings.Files.SaveConfig(c.Request.Context(), cfg); err != nil {
		storageError(c, err)
		return
	}
	oplog.SetDetail(c, gin.H{"key": "file_storage", "provider": cfg.Provider})
	a.fileStorage(c)
}

func (a *API) testFileStorage(c *gin.Context) {
	var in struct {
		Config  filestorage.Config   `json:"config"`
		Request *filestorage.Request `json:"request"`
		Receipt *filestorage.Receipt `json:"receipt"`
	}
	if c.ShouldBindJSON(&in) != nil || (in.Request == nil) == (in.Receipt == nil) {
		httpx.ErrorL(c, http.StatusBadRequest, "请选择测试图片或提交上传回执")
		return
	}
	a.runStorageTest(c, in.Config, in.Request, in.Receipt)
}

func (a *API) runStorageTest(c *gin.Context, cfg filestorage.Config, request *filestorage.Request, receipt *filestorage.Receipt) {
	ctx := c.Request.Context()
	svc, err := a.d.Settings.Files.Test(ctx, cfg)
	if err != nil {
		storageError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	scope := filestorage.Scope{Owner: "test:" + strconv.FormatInt(adminsession.UserID(c), 10), Dir: "wxcp-storage-test", MaxBytes: 512 * 1024, Formats: []string{"png", "jpeg"}}
	if request != nil {
		form, err := svc.Prepare(ctx, scope, *request)
		if err != nil {
			storageError(c, err)
			return
		}
		httpx.OK(c, form)
		return
	}
	file, err := svc.Confirm(ctx, scope, *receipt)
	if err != nil {
		storageError(c, err)
		return
	}
	var internal *bool
	if cfg.Provider == "oss" && cfg.Internal || cfg.Provider == "gfs" {
		ok := svc.TestInternal(ctx, file) == nil
		internal = &ok
	}
	httpx.OK(c, gin.H{"url": file.URL, "internal": internal})
}
