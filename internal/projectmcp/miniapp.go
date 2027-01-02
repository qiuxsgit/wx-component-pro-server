package projectmcp

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
)

type MPResult map[string]any

// RecordMP only copies identifiers, never the extension configuration or response text.
// The return value indicates an incomplete operation even if the handler returned HTTP 200.
func RecordMP(detail map[string]any, raw json.RawMessage, value any) bool {
	var args map[string]json.RawMessage
	_ = json.Unmarshal(raw, &args)
	for _, k := range []string{"draft_id", "project_id", "template_id", "version_id", "audit_id"} {
		var v string
		if json.Unmarshal(args[k], &v) != nil {
			continue
		}
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 && strconv.FormatInt(n, 10) == v {
			detail[k] = v
		}
	}
	if flag := string(args["auto_release"]); flag == "true" || flag == "false" {
		detail["auto_release"] = flag == "true"
	}
	result, _ := value.(MPResult)
	for _, k := range []string{"template_id", "version_id", "audit_id", "auto_release", "status"} {
		if result[k] != nil {
			detail[k] = result[k]
		}
	}
	return result["completed"] == false
}

func (d Services) prepareDraft(ctx context.Context, tid int64, p *PendingAction) error {
	var in struct {
		Draft   *int64 `json:"draft_id,string"`
		Created *int64 `json:"draft_created_at"`
		Project int64  `json:"project_id,string"`
	}
	if json.Unmarshal(p.Arguments, &in) != nil || in.Draft == nil || *in.Draft < 0 || in.Created == nil || in.Project <= 0 {
		return project.ErrInput
	}
	if d.TemplateProjects == nil {
		return operationError("MP_UNAVAILABLE")
	}
	pr, err := d.TemplateProjects.Project(ctx, in.Project)
	if err != nil || !pr.VisibleTo(tid) {
		return tenant.ErrForbidden
	}
	var source string
	item, err := d.TemplateProjects.FindImport(ctx, *in.Draft, *in.Created, 0)
	switch {
	case err == nil:
		if item.ProjectID != pr.ID {
			return project.ErrConflict
		}
		source = item.SourceAppID
	case errors.Is(err, sql.ErrNoRows):
		svc, err := d.MP(ctx)
		if err != nil {
			return err
		}
		drafts, err := svc.Drafts(ctx)
		if err != nil {
			return err
		}
		for _, draft := range drafts {
			if draft.DraftID == *in.Draft && draft.CreateTime == *in.Created {
				source = draft.SourceMiniprogramAppID
				break
			}
		}
	default:
		return err
	}
	if source == "" || !slices.Contains(pr.SourceAppIDs, source) {
		return tenant.ErrForbidden
	}
	p.DraftScope = mpdev.NewDraftScope(pr, source)
	visibility := "仅本工作空间"
	if pr.Visibility == mpdev.TemplateCommon || len(pr.Tenants) > 1 {
		visibility = "与其他获授权工作空间共享，即使体验版提交失败也保留模板"
	}
	p.Summary += fmt.Sprintf("\n开发 AppID %s\n模板项目 %s（%s）", source, pr.Name, visibility)
	return nil
}
