package projectmcp

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
)

const (
	pendingPrefix = "wxcp:mcp:pending:"
	receiptPrefix = "wxcp:mcp:result:"
	pendingTTL    = 10 * time.Minute
)

type PendingAction struct {
	Actor          project.Actor
	TokenID        int64
	TokenVersion   int
	TokenName      string
	Summary        string
	Tool           string
	AppID, Binding string
	Arguments      json.RawMessage
	ExpiresAt      int64
	KeyVersion     string
	KeyScope       map[string]string
	keyImpact      *tenant.KeyImpact
	DraftScope     *mpdev.DraftScope
}
type confirmationLink struct {
	State     string `json:"state"`
	ID        string `json:"request_id"`
	URL       string `json:"confirm_url"`
	ExpiresAt int64  `json:"expires_at"`
}

func (d Services) request(ctx context.Context, i project.Identity, t target, name string, raw json.RawMessage) (confirmationLink, error) {
	var link confirmationLink
	if !slices.Contains(approvalTools, name) || isKeyApproval(name) || len(raw) > 2<<20 {
		return link, project.ErrInput
	}
	summary, err := d.actionSummary(ctx, i, t, name, raw)
	if err != nil {
		return link, err
	}
	p := PendingAction{Summary: summary, Tool: name, AppID: t.AppID, Binding: t.Binding, Arguments: raw}
	if name == "import_and_commit_mp_code" {
		if err := d.prepareDraft(ctx, i.TenantID, &p); err != nil {
			return link, err
		}
	}
	return d.saveRequest(ctx, i, p)
}

func (d Services) saveRequest(ctx context.Context, i project.Identity, p PendingAction) (confirmationLink, error) {
	var link confirmationLink
	if len(p.Arguments) > 2<<20 {
		return link, project.ErrInput
	}
	if d.Origins == nil || d.Cache == nil {
		return link, operationError("CONSOLE_UNAVAILABLE")
	}
	origins, err := d.Origins(ctx)
	if err != nil || origins.Console == "" {
		return link, operationError("CONSOLE_UNAVAILABLE")
	}
	p.Actor, p.TokenID, p.TokenVersion, p.TokenName = i.Actor, i.ID, i.Version, i.Name
	p.ExpiresAt = time.Now().Add(pendingTTL).Unix()
	key := rand.Text()
	data, err := json.Marshal(p)
	if err != nil {
		return link, err
	}
	if err = d.Cache.Set(ctx, pendingPrefix+key, string(data), pendingTTL); err != nil {
		return link, err
	}
	link = confirmationLink{State: "confirmation_required", ID: key, ExpiresAt: p.ExpiresAt, URL: fmt.Sprintf("%s/tenants/%d/settings/profile?tab=tokens&mcp_confirm=%s", origins.Console, i.TenantID, url.QueryEscape(key))}
	return link, nil
}

// Preview is for the authenticated human only. Recipient identifiers never
// appear in the preview, the operation log or the MCP result.
func (p PendingAction) Preview() map[string]any {
	args := p.Arguments
	if p.keyImpact != nil {
		return p.keyPreview()
	}
	if p.Tool == "mass_send" {
		var fields map[string]json.RawMessage
		if json.Unmarshal(args, &fields) == nil {
			var audience struct {
				Kind    string   `json:"kind"`
				OpenIDs []string `json:"openids"`
			}
			if json.Unmarshal(fields["audience"], &audience) == nil && audience.Kind == "openids" {
				fields["audience"], _ = json.Marshal(map[string]any{"kind": "openids", "count": len(audience.OpenIDs)})
				args, _ = json.Marshal(fields)
			}
		}
	}
	return map[string]any{"summary": p.Summary, "tool": p.Tool, "token_name": p.TokenName, "arguments": args, "expires_at": p.ExpiresAt}
}

// Recheck verifies the same token, permissions and binding before confirmation or after template import.
func (d Services) Recheck(ctx context.Context, s *project.Store, p PendingAction) error {
	i, err := s.TokenIdentity(ctx, p.TokenID)
	if err != nil {
		return err
	}
	if i.Actor != p.Actor || i.Version != p.TokenVersion {
		return tenant.ErrForbidden
	}
	a, err := loadAccess(ctx, s, i, d.OA != nil)
	if err != nil {
		return err
	}
	acct, _ := a.account(p.AppID)
	if acct.Binding != p.Binding || acct.AppID != p.AppID {
		return tenant.ErrForbidden
	}
	if err = a.authorizeArgs(p.Tool, acct, p.Arguments); err != nil {
		return err
	}
	if isKeyApproval(p.Tool) {
		if _, err := p.keyApproval(ctx, s, i, a, false); err != nil {
			return err
		}
	}
	return nil
}

// Pending revalidates both the creator and their current authority before
// consuming the immutable request. A different user cannot burn the ticket.
func (d Services) Pending(ctx context.Context, s *project.Store, actor project.Actor, key string, consume bool) (PendingAction, error) {
	var p PendingAction
	raw, ok, err := d.Cache.Get(ctx, pendingPrefix+key)
	if err != nil {
		return p, err
	}
	if !ok || json.Unmarshal([]byte(raw), &p) != nil || p.Actor != actor || p.ExpiresAt <= time.Now().Unix() || !slices.Contains(approvalTools, p.Tool) {
		return p, tenant.ErrForbidden
	}
	if err := d.Recheck(ctx, s, p); err != nil {
		return p, err
	}
	if consume {
		consumed, ok, err := d.Cache.GetDel(ctx, pendingPrefix+key)
		if err != nil {
			return p, err
		}
		if !ok || raw != consumed {
			return p, tenant.ErrForbidden
		}
	}
	return p, nil
}

type receipt struct {
	Actor                project.Actor
	TokenID              int64
	Version              int
	AppID, Binding, Tool string
	State                string
	Result               json.RawMessage
	KeyScope             map[string]string
}

func (d Services) Record(ctx context.Context, key string, p PendingAction, state string, result any) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	payload, err := json.Marshal(result)
	if err != nil {
		return err
	}
	b, err := json.Marshal(receipt{p.Actor, p.TokenID, p.TokenVersion, p.AppID, p.Binding, p.Tool, state, payload, p.KeyScope})
	if err != nil {
		return err
	}
	return d.Cache.Set(ctx, receiptPrefix+key, string(b), pendingTTL)
}
func (d Services) result(ctx context.Context, i project.Identity, a access, raw json.RawMessage) (any, error) {
	var req struct {
		RequestID string `json:"request_id"`
	}
	if json.Unmarshal(raw, &req) != nil || len(req.RequestID) != 26 {
		return nil, project.ErrInput
	}
	var r receipt
	b, ok, err := d.Cache.Get(ctx, receiptPrefix+req.RequestID)
	if err != nil {
		return nil, err
	}
	if !ok {
		b, ok, err = d.Cache.Get(ctx, pendingPrefix+req.RequestID)
		if err != nil {
			return nil, err
		}
		var p PendingAction
		if !ok || json.Unmarshal([]byte(b), &p) != nil {
			return nil, operationError("REQUEST_NOT_FOUND")
		}
		r = receipt{Actor: p.Actor, TokenID: p.TokenID, Version: p.TokenVersion, AppID: p.AppID, Binding: p.Binding, Tool: p.Tool, State: "confirmation_required", KeyScope: p.KeyScope}
	} else if err = json.Unmarshal([]byte(b), &r); err != nil {
		return nil, err
	}
	t, _ := a.account(r.AppID)
	if r.Actor != i.Actor || r.TokenID != i.ID || r.Version != i.Version || t.Binding != r.Binding || !a.allowed(r.Tool, t) || isKeyApproval(r.Tool) && !a.hasKeyScope(r.KeyScope) {
		return nil, tenant.ErrForbidden
	}
	return map[string]any{"tool": r.Tool, "state": r.State, "result": r.Result}, nil
}

func (d Services) ExecuteConfirmed(ctx context.Context, s *project.Store, p PendingAction, requestID string) (any, error) {
	if !slices.Contains(approvalTools, p.Tool) {
		return nil, tenant.ErrForbidden
	}
	i := project.Identity{Actor: p.Actor, Token: project.Token{ID: p.TokenID, Version: p.TokenVersion}}
	if strings.HasPrefix(grantFor(p.Tool), "oa.") {
		t := target{AppID: p.AppID, Binding: p.Binding}
		return d.sendOA(ctx, i, t, p.Tool, p.Arguments, arguments{}, requestID, true)
	}
	i, err := s.TokenIdentity(ctx, p.TokenID)
	if err != nil {
		return nil, err
	}
	if i.Actor != p.Actor || i.Version != p.TokenVersion {
		return nil, tenant.ErrForbidden
	}
	if isKeyApproval(p.Tool) {
		a, err := loadAccess(ctx, s, i, false)
		if err != nil {
			return nil, err
		}
		return p.keyApproval(ctx, s, i, a, true)
	}
	return projectChange(ctx, s, i, p.Tool, p.Arguments)
}
