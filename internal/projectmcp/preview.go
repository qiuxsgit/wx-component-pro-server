package projectmcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
)

// Use the existing read tools under the same token. An agent-supplied summary
// must never stand in for the title or recipient count shown to the approver.
func (d Services) actionSummary(ctx context.Context, i project.Identity, t target, name string, raw json.RawMessage) (string, error) {
	var input struct {
		MediaID  string          `json:"media_id"`
		Revision string          `json:"revision"`
		DraftID  string          `json:"draft_id"`
		Version  int             `json:"version"`
		Audience json.RawMessage `json:"audience"`
	}
	if json.Unmarshal(raw, &input) != nil {
		return "", project.ErrInput
	}
	read := func(tool string, fields map[string]any, out any) error {
		fields["appid"] = t.AppID
		data, err := json.Marshal(fields)
		if err != nil {
			return err
		}
		value, err := d.oaCall(ctx, i, t, tool, data, arguments{}, "")
		if err != nil {
			return err
		}
		body, ok := value.(json.RawMessage)
		if !ok {
			return operationError("INVALID_PREVIEW")
		}
		return json.Unmarshal(body, out)
	}
	switch name {
	case "publish_article", "mass_send":
		var draft struct {
			Revision string `json:"revision"`
			Articles []struct {
				Title string `json:"title"`
			} `json:"articles"`
		}
		if err := read("get_wechat_draft", map[string]any{"media_id": input.MediaID}, &draft); err != nil {
			return "", err
		}
		if draft.Revision == "" || input.Revision != draft.Revision || len(draft.Articles) == 0 {
			return "", operationError("REVISION_CONFLICT")
		}
		var lines []string
		for idx, article := range draft.Articles {
			lines = append(lines, fmt.Sprintf("%d. %s", idx+1, article.Title))
		}
		if name == "mass_send" {
			var estimate struct {
				Count   int `json:"count"`
				Batches int `json:"batches"`
			}
			if err := read("estimate_mass_audience", map[string]any{"audience": input.Audience}, &estimate); err != nil {
				return "", err
			}
			lines = append(lines, fmt.Sprintf("预计触达 %d 人，分 %d 批。实际人数以执行时为准。", estimate.Count, estimate.Batches))
		}
		return strings.Join(lines, "\n"), nil
	case "publish_menu":
		var state struct {
			Drafts []struct {
				ID      string          `json:"id"`
				Version int             `json:"version"`
				Name    string          `json:"name"`
				Button  json.RawMessage `json:"button"`
			} `json:"drafts"`
		}
		if err := read("get_menu_drafts", map[string]any{}, &state); err != nil {
			return "", err
		}
		for _, draft := range state.Drafts {
			if draft.ID == input.DraftID && draft.Version == input.Version {
				return fmt.Sprintf("菜单「%s」\n%s", draft.Name, draft.Button), nil
			}
		}
		return "", operationError("REVISION_CONFLICT")
	case "commit_mp_code", "import_and_commit_mp_code", "release_mp_version", "revert_mp_version":
		mp, err := d.MP(ctx)
		if err != nil {
			return "", err
		}
		slots, err := mp.Slots(ctx, t.AppID)
		if err != nil {
			return "", err
		}
		lines := []string{}
		if slots.Trial != nil {
			lines = append(lines, "当前体验版 "+slots.Trial.UserVersion)
		}
		if slots.Released != nil {
			lines = append(lines, "当前现网版 "+slots.Released.UserVersion)
		}
		if slots.Approved != nil {
			lines = append(lines, "已通过审核 "+slots.Approved.UserVersion)
		}
		return strings.Join(lines, "\n"), nil
	}
	return "", nil
}

func isKeyApproval(name string) bool {
	return name == "patch_key_bindings" || name == "update_key_policy"
}

func (p PendingAction) keyPreview() map[string]any {
	return map[string]any{"tool": p.Tool, "token_name": p.TokenName, "expires_at": p.ExpiresAt,
		"arguments": map[string]any{"change": p.Arguments, "impact": p.keyImpact}}
}
