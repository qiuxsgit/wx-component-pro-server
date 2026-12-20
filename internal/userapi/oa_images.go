package userapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"log/slog"
	"strconv"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/aicredit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"github.com/gin-gonic/gin"
)

// Image metadata can cross the service boundary. API keys and client settings cannot.
type oaImageModel struct {
	oaedit.SelectedImageModel
	Digest      []byte
	CallbackURL string
	Fragments   map[string]string
}

type oaImageRun struct {
	WorkspaceID, ActorID, JobID, EntryID int64
	AppID, Operation, Prompt, TaskID     string
	Deadline                             time.Time
	Model                                oaImageModel
}

func (a *API) registerOAImages(g *gin.RouterGroup) {
	models, credits := a.deps.ImageModels, a.deps.OfficialAICredits
	if models == nil || credits == nil {
		return
	}
	images := g.Group("/internal/oa/images")
	images.POST("/model", imageHandler(a, func(ctx context.Context, _ struct{}) (oaImageModel, error) {
		model, err := a.oaImageModel(ctx)
		if err == nil {
			model.Fragments, err = models.ImageFragments(ctx)
		}
		return model, err
	}))
	images.POST("/quote", imageHandler(a, func(ctx context.Context, in struct {
		ModelID int64
		Spec    oaedit.ImageSpec
	}) (aicredit.ImageQuote, error) {
		return credits.QuoteImage(ctx, in.ModelID, in.Spec)
	}))
	images.POST("/begin", imageHandler(a, func(ctx context.Context, in aicredit.ImageBegin) (aicredit.Entry, error) {
		if _, err := a.oaBinding(ctx, in.WorkspaceID, in.AppID, ""); err != nil {
			return aicredit.Entry{}, err
		}
		return credits.BeginImage(ctx, in)
	}))
	images.POST("/entry", imageHandler(a, func(ctx context.Context, in struct{ WorkspaceID, EntryID int64 }) (aicredit.Entry, error) {
		return credits.ImageCreditEntry(ctx, in.WorkspaceID, in.EntryID)
	}))
	images.POST("/finish", imageHandler(a, func(ctx context.Context, in aicredit.ImageFinish) (struct{}, error) {
		return struct{}{}, credits.FinishImage(ctx, in)
	}))
	images.POST("/generate", imageHandler(a, a.generateImage))
	images.POST("/submit", imageHandler(a, a.submitImage))
	images.POST("/query", imageHandler(a, func(ctx context.Context, in oaImageRun) (oaedit.ToAPIsImageTask, error) {
		return models.QueryToAPIsImage(a.imageAccess(ctx, in), in.Model.ProviderID, in.Model.BaseURL, in.Model.Digest, in.TaskID)
	}))
	images.POST("/download", imageHandler(a, func(ctx context.Context, url string) ([]byte, error) {
		return oaedit.NewToAPIsImageClient("", "", nil).Download(ctx, url)
	}))
}

// Business errors carry stable codes. A duplicate reservation also carries the
// original entry so OA can recover if the first reply never reached it.
func imageHandler[I, O any](a *API, call func(context.Context, I) (O, error)) gin.HandlerFunc {
	return func(c *gin.Context) {
		var in I
		if !a.readOARequestLimit(c, &in, 128<<10) {
			return
		}
		out, err := call(c.Request.Context(), in)
		code := ""
		switch {
		case err == nil:
		case errors.Is(err, aicredit.ErrQuoteChanged):
			code = "quote_changed"
		case errors.Is(err, oaedit.ErrModelNotFound):
			code = "model"
		case errors.Is(err, oaedit.ErrPriceUnavailable):
			code = "price"
		case errors.Is(err, aicredit.ErrInput):
			code = "input"
		case errors.Is(err, aicredit.ErrInsufficient):
			code = "insufficient"
		case errors.Is(err, aicredit.ErrDuplicate):
			code = "duplicate"
		case errors.Is(err, aicredit.ErrAlreadyStarted):
			code = "started"
		case errors.Is(err, oaedit.ErrToAPIsSubmissionRejected):
			code = "rejected"
		case errors.Is(err, oaedit.ErrToAPIsSubmissionUnknown):
			code = "unknown"
		default:
			httpx.ErrorL(c, 503, "图片服务暂不可用")
			return
		}
		httpx.OK(c, gin.H{"Result": out, "Error": code})
	}
}

func (a *API) oaImageModel(ctx context.Context) (oaImageModel, error) {
	m, err := a.deps.ImageModels.ImageModel(ctx)
	if err != nil {
		return oaImageModel{}, err
	}
	digest := sha256.Sum256([]byte(m.Key))
	out := oaImageModel{SelectedImageModel: m, Digest: digest[:]}
	if m.Platform == "toapis" {
		if !a.deps.ImageOpsEnabled {
			return oaImageModel{}, aicredit.ErrUnavailable
		}
		out.CallbackURL, err = a.deps.ToAPIsCallback(ctx, m.WebhookConfigured)
	}
	return out, err
}

// Reload credentials locally; never run a different model or connection under
// the reservation captured by the remote job.
func (a *API) imageExecution(ctx context.Context, in oaImageRun, async bool) (oaImageModel, aicredit.Entry, error) {
	var entry aicredit.Entry
	m, err := a.oaImageModel(ctx)
	if err != nil {
		return m, entry, err
	}
	if m.ID != in.Model.ID || m.Model != in.Model.Model || m.ProviderID != in.Model.ProviderID || m.Spec != in.Model.Spec || m.Meter != in.Model.Meter ||
		m.Platform != in.Model.Platform || (m.Platform == "toapis") != async || m.BaseURL != in.Model.BaseURL || m.CallbackURL != in.Model.CallbackURL || !bytes.Equal(m.Digest, in.Model.Digest) {
		return m, entry, aicredit.ErrQuoteChanged
	}
	if _, err = a.oaBinding(ctx, in.WorkspaceID, in.AppID, ""); err != nil {
		return m, entry, err
	}
	credits := a.deps.OfficialAICredits
	if in.EntryID == 0 {
		q, err := credits.QuoteImage(ctx, m.ID, m.Spec)
		if err == nil && q.Enabled {
			err = aicredit.ErrQuoteChanged
		}
		return m, entry, err
	}
	entry, err = credits.ImageCreditEntry(ctx, in.WorkspaceID, in.EntryID)
	if err != nil {
		return m, entry, err
	}
	if entry.State != aicredit.Running || entry.ActorID != in.ActorID || entry.AppID != in.AppID || entry.ModelID != m.ID ||
		entry.Operation != in.Operation || len(entry.Stages) != 1 || entry.Stages[0].ImageSpec == nil || *entry.Stages[0].ImageSpec != m.Spec {
		return m, entry, aicredit.ErrDuplicate
	}
	if async {
		err = credits.ClaimAsyncImage(ctx, in.WorkspaceID, in.EntryID)
	}
	return m, entry, err
}

func (a *API) imageAccess(ctx context.Context, in oaImageRun) context.Context {
	return oaedit.WithModelAccess(ctx, oaedit.ModelAccess{WorkspaceID: in.WorkspaceID, UserID: in.ActorID, AppID: in.AppID,
		RunKey: "image-" + strconv.FormatInt(in.JobID, 10), Round: 1, Operation: in.Operation, ProviderName: in.Model.ProviderName, Model: in.Model.Model}, a.deps.ImageModels.SaveModelAccess)
}

func (a *API) generateImage(ctx context.Context, in oaImageRun) (oaedit.GeneratedImage, error) {
	ctx, cancel := context.WithDeadline(ctx, in.Deadline)
	defer cancel()
	m, entry, err := a.imageExecution(ctx, in, false)
	if err != nil {
		return oaedit.GeneratedImage{}, err
	}
	run, err := a.deps.OfficialAICredits.StartImageUsage(ctx, in.JobID, in.WorkspaceID, in.ActorID, in.AppID, in.Operation, in.Deadline, m.SelectedImageModel, entry)
	if err != nil {
		return oaedit.GeneratedImage{}, err
	}
	result, err := oaedit.GenerateImage(a.imageAccess(ctx, in), m.SelectedImageModel, in.Prompt)
	store, stop := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
	defer stop()
	if usageErr := run.Finish(store, result, time.Now().UTC()); usageErr != nil {
		slog.ErrorContext(store, "图片用量记录更新失败", "job_id", in.JobID, "err", usageErr)
	}
	return result, err
}

func (a *API) submitImage(ctx context.Context, in oaImageRun) (oaedit.ToAPIsImageTask, error) {
	m, _, err := a.imageExecution(ctx, in, true)
	if err != nil {
		if errors.Is(err, aicredit.ErrAlreadyStarted) {
			return oaedit.ToAPIsImageTask{}, oaedit.ErrToAPIsSubmissionUnknown
		}
		return oaedit.ToAPIsImageTask{}, oaedit.ErrToAPIsSubmissionRejected
	}
	client := oaedit.NewToAPIsImageClient(m.BaseURL, m.Key, m.HTTPClient)
	return client.Submit(a.imageAccess(ctx, in), oaedit.ToAPIsImageRequest{Model: m.Model, Prompt: in.Prompt, N: 1, CallbackURL: m.CallbackURL})
}
