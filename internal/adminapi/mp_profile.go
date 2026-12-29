package adminapi

import (
	"bytes"
	"context"
	"errors"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"mime/multipart"
	"net/http"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/upstreamerr"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type MPProfileService interface {
	OABasicInfo(context.Context, string) (*wxopen.MPBasicInfo, error)
	SetOAAvatar(context.Context, string, mpdev.ProfileImage, func() bool) error
	SetOASignature(context.Context, string, string, func() bool) error
	SetMPAvatar(context.Context, string, mpdev.ProfileImage) error
	SetMPName(context.Context, string, string, string, []mpdev.ProfileImage) (*mpdev.NameResult, error)
	CheckMPName(context.Context, string, string) (*wxopen.MPNameCheck, error)
	MPBasicInfo(context.Context, string) (*mpdev.BasicInfo, error)
	MPSearchable(context.Context, string) (bool, error)
	SetMPSearchable(context.Context, string, bool) error
	SetMPSignature(context.Context, string, string) error
}

func (a *API) mpSettingsRoutes(member tenantperm.Key) []AuthorizerRoute {
	return append(a.categoryRoutes(member),
		AuthorizerRoute{"GET", "/oa/basic-info", member, a.oaProfile},
		AuthorizerRoute{"POST", "/oa/basic-info/avatar", tenantperm.OfficialProfileManage, a.oaProfile},
		AuthorizerRoute{"POST", "/oa/basic-info/signature", tenantperm.OfficialProfileManage, a.oaProfile},
		AuthorizerRoute{"GET", "/basic-info", member, a.mpProfile},
		AuthorizerRoute{"GET", "/basic-info/search", member, a.mpProfile},
		AuthorizerRoute{"POST", "/basic-info/avatar", tenantperm.MPProfileManage, a.mpProfile},
		AuthorizerRoute{"POST", "/basic-info/name", tenantperm.MPProfileManage, a.mpProfile},
		AuthorizerRoute{"POST", "/basic-info/check-name", tenantperm.MPProfileManage, a.mpProfile},
		AuthorizerRoute{"POST", "/basic-info/search", tenantperm.MPProfileManage, a.mpProfile},
		AuthorizerRoute{"POST", "/basic-info/signature", tenantperm.MPProfileManage, a.mpProfile},
	)
}

func (a *API) mpProfile(c *gin.Context) {
	svc, id, ok := a.mpService(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	action := path.Base(c.FullPath())
	var data any
	var err error
	if c.Request.Method == http.MethodGet {
		if action == "search" {
			var searchable bool
			searchable, err = svc.MPSearchable(ctx, id)
			data = gin.H{"searchable": searchable}
		} else {
			data, err = svc.MPBasicInfo(ctx, id)
		}
	} else {
		if a.recheckOwnership != nil && c.GetHeader("X-Workspace-Request") != "1" {
			httpx.ErrorL(c, 400, "请从工作台提交资料修改")
			return
		}
		if action != "name" && action != "avatar" && !a.allowAuthorizerWrite(c) {
			return
		}
		oplog.SetDetail(c, map[string]any{"action": action})
		switch action {
		case "avatar", "name":
			name, proof, images, ok := readProfileImages(c, action)
			if !ok || !a.allowAuthorizerWrite(c) {
				return
			}
			if action == "avatar" {
				err = svc.SetMPAvatar(ctx, id, images[0])
			} else {
				data, err = svc.SetMPName(ctx, id, name, proof, images)
			}
		case "search":
			var in struct {
				Searchable *bool `json:"searchable"`
			}
			if c.ShouldBindJSON(&in) != nil || in.Searchable == nil {
				httpx.ErrorL(c, 400, "请选择是否允许微信搜索")
				return
			}
			oplog.SetDetail(c, map[string]any{"action": action, "searchable": *in.Searchable})
			err = svc.SetMPSearchable(ctx, id, *in.Searchable)
		case "check-name":
			var in struct {
				Name string `json:"nick_name"`
			}
			if c.ShouldBindJSON(&in) != nil || !validMPName(in.Name) {
				httpx.ErrorL(c, 400, "请填写名称，不能包含“小程序”")
				return
			}
			data, err = svc.CheckMPName(ctx, id, strings.TrimSpace(in.Name))
		case "signature":
			text, ok := readProfileSignature(c)
			if !ok {
				return
			}
			err = svc.SetMPSignature(ctx, id, text)
		}
	}
	if err != nil {
		profileError(c, err)
		return
	}
	httpx.OK(c, data)
}

func validMPName(name string) bool {
	return strings.TrimSpace(name) != "" && !strings.Contains(name, "小程序")
}

func profileError(c *gin.Context, err error) {
	if errors.Is(err, wxopen.ErrProfileReceipt) || errors.Is(err, mpdev.ErrNamePending) || errors.Is(err, mpdev.ErrNameSave) {
		httpx.ErrorL(c, 409, err.Error())
		return
	}
	if errors.Is(err, mpdev.ErrNotOfficialAccount) || errors.Is(err, mpdev.ErrOAProfilePermission) || errors.Is(err, mpdev.ErrNameProof) || errors.Is(err, mpdev.ErrSameName) || errors.Is(err, mpdev.ErrNameCheckPermission) {
		httpx.ErrorL(c, 400, err.Error())
		return
	}
	if errors.Is(err, authorizer.ErrNeedReauth) {
		httpx.ErrorL(c, 400, "此微信账号授权已失效，请重新授权")
		return
	}
	var apiErr *wxopen.APIError
	if errors.As(err, &apiErr) {
		msg := map[int]string{
			91003: "当前无法改名，请核对小程序审核状态",
			91004: "名称不符合微信要求，请修改后再试",
			91007: "名称已被占用，请换一个名称",
			91009: "请补充证明材料后重新提交",
			91019: "小程序正在审核中，请稍后再试",
			91028: "试用小程序不支持在这里改名",
			91029: "改名额度已用完，可前往微信公众平台申请认证改名",
			91001: "仅通过 API 注册的小程序可在这里改名",
			53202: "头像修改次数已用完",
			40007: "微信未能识别图片，请重新选择后再试",
			91011: "微信未找到改名审核单，请在微信公众平台核对",
			41033: "微信仅允许通过 API 注册的小程序检测名称",
			53010: "名称格式不符合微信要求",
			53011: "名称检测过于频繁，请稍后再试",
			53012: "微信禁止使用此名称",
			53013: "名称已被占用，请换一个名称",
			53200: "本月功能介绍修改次数已用完",
			53201: "功能介绍包含受限内容，请修改后再试",
			53204: "功能介绍需包含至少 4 个汉字，最多 120 个字符",
			85083: "微信已限制此小程序的搜索设置，暂时无法修改",
		}[apiErr.ErrCode]
		if msg != "" {
			httpx.ErrorS(c, httpx.SubWechatAPIError, msg)
			return
		}
	}
	upstreamerr.MPFail(c, err)
}

const maxProfileImage = 2 << 20

// 限制整次请求并在内存中校验所有文件，避免把证件写入临时目录或提前传给微信。
func readProfileImages(c *gin.Context, action string) (string, string, []mpdev.ProfileImage, bool) {
	count := 1
	if action == "name" {
		count = 6
	}
	limit := int64(count*maxProfileImage + 64*1024)
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
	if err := c.Request.ParseMultipartForm(limit); err != nil {
		httpx.ErrorL(c, 400, "无法读取图片，请检查文件大小和格式")
		return "", "", nil, false
	}
	form := c.Request.MultipartForm
	key, name := "file", ""
	if action == "name" {
		name = strings.TrimSpace(c.Request.PostForm.Get("nick_name"))
		if !validMPName(name) {
			httpx.ErrorL(c, 400, "请填写名称，不能包含“小程序”")
			return "", "", nil, false
		}
		key = "license"
		if len(form.File["id_card"]) != 0 {
			key = "id_card"
		}
	}
	files := form.File[key]
	extra := form.File["extra"]
	expectedKeys := 1
	if len(extra) > 0 {
		expectedKeys++
	}
	if len(files) != 1 || len(extra) >= count || len(form.File) != expectedKeys {
		httpx.ErrorL(c, 400, "请选择一张头像或一份主体证明，改名最多附加 5 张其他证明")
		return "", "", nil, false
	}
	var images []mpdev.ProfileImage
	for _, f := range append(files, extra...) {
		img, ok := profileImage(f, action == "avatar")
		if !ok {
			httpx.ErrorL(c, 400, "请选择不超过 2 MB 的 JPG、PNG 或 GIF 图片，头像需裁为正方形")
			return "", "", nil, false
		}
		images = append(images, img)
	}
	return name, key, images, true
}

func profileImage(h *multipart.FileHeader, square bool) (mpdev.ProfileImage, bool) {
	var out mpdev.ProfileImage
	if h.Size > maxProfileImage {
		return out, false
	}
	file, err := h.Open()
	if err != nil {
		return out, false
	}
	defer file.Close() //nolint:errcheck // 只读内存文件
	data, err := io.ReadAll(file)
	if err != nil {
		return out, false
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || square && cfg.Width != cfg.Height {
		return out, false
	}
	if format == "jpeg" {
		format = "jpg"
	}
	return mpdev.ProfileImage{Name: "image." + format, Data: data}, true
}

func readProfileSignature(c *gin.Context) (string, bool) {
	var in struct {
		Signature string `json:"signature"`
	}
	if c.ShouldBindJSON(&in) != nil {
		httpx.ErrorL(c, 400, "请填写功能介绍")
		return "", false
	}
	text := strings.TrimSpace(in.Signature)
	han := 0
	for _, r := range text {
		if unicode.Is(unicode.Han, r) {
			han++
		}
	}
	if han < 4 || utf8.RuneCountInString(text) > 120 {
		httpx.ErrorL(c, 400, "功能介绍需包含至少 4 个汉字，最多 120 个字符")
		return "", false
	}
	return text, true
}
