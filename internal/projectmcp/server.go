// Package projectmcp exposes the personal, workspace-scoped MCP endpoint.
package projectmcp

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mcp"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type tool struct {
	name               string
	write              bool
	required, optional []string
}

var tools = []tool{
	{"list_projects", false, nil, nil},
	{"list_files", false, []string{"project_id"}, []string{"query"}},
	{"read_file", false, []string{"project_id", "id"}, nil},
	{"create_file", true, []string{"project_id", "parent_id", "name", "kind"}, []string{"text", "image"}},
	{"update_file", true, []string{"project_id", "id", "parent_id", "name", "kind", "version"}, []string{"text", "image"}},
	{"delete_file", true, []string{"project_id", "id", "version"}, nil},
}

func (t tool) schema() map[string]any {
	fields := map[string]any{}
	for _, name := range append(t.required, t.optional...) {
		field := map[string]any{"type": "string"}
		if name == "version" {
			field["type"] = "integer"
		}
		if name == "kind" {
			field["enum"] = []string{"dir", "text", "image"}
		}
		fields[name] = field
	}
	return map[string]any{"type": "object", "properties": fields, "additionalProperties": false, "required": append([]string{}, t.required...)}
}

type args struct {
	project.Node
	ProjectID int64  `json:"project_id,string"`
	Query     string `json:"query"`
}

func (t tool) call(ctx context.Context, s *project.Store, i project.Identity, in *args) (any, error) {
	if t.name == "list_projects" {
		list, err := s.List(ctx, i.Actor)
		out := []project.Project{}
		for _, p := range list {
			if i.Allows(p.ID, false) {
				p.MemberIDs = nil
				out = append(out, p)
			}
		}
		return out, err
	}
	if in.ProjectID <= 0 || !i.Allows(in.ProjectID, t.write) {
		return nil, tenant.ErrForbidden
	}
	switch t.name {
	case "list_files":
		return s.Nodes(ctx, i.Actor, in.ProjectID, in.Query)
	case "read_file":
		return s.Read(ctx, i.Actor, in.ProjectID, in.ID)
	case "create_file", "update_file":
		if t.name == "create_file" && in.ID != 0 || t.name == "update_file" && in.ID <= 0 {
			return nil, project.ErrInput
		}
		err := s.SaveNode(ctx, i.Actor, in.ProjectID, &in.Node)
		return map[string]any{"id": strconv.FormatInt(in.ID, 10), "version": in.Version}, err
	case "delete_file":
		return nil, s.DeleteNode(ctx, i.Actor, in.ProjectID, in.ID, in.Version)
	}
	return nil, project.ErrInput
}

func (t tool) parse(raw json.RawMessage, in *args) error {
	if len(raw) == 0 && len(t.required) == 0 {
		return nil
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return project.ErrInput
	}
	for _, k := range t.required {
		if fields[k] == nil {
			return project.ErrInput
		}
	}
	for k, v := range fields {
		if string(v) == "null" || !slices.Contains(t.required, k) && !slices.Contains(t.optional, k) {
			return project.ErrInput
		}
	}
	if json.Unmarshal(raw, in) != nil {
		return project.ErrInput
	}
	return nil
}
func (t tool) handler(s *project.Store, logs *oplog.Repository, i project.Identity, requestID string) sdk.ToolHandler {
	return func(ctx context.Context, r *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		var in args
		var value any
		err := t.parse(r.Params.Arguments, &in)
		rec := oplog.Record{Actor: oplog.Actor{Type: oplog.ActorTenant, ID: i.UserID, Name: account.MaskPhone(i.Phone)}, Target: oplog.Target{TenantID: &i.TenantID}, Action: "project.mcp." + t.name, RequestID: requestID, CreatedAt: time.Now(),
			Detail: map[string]any{"source": "mcp", "token_id": strconv.FormatInt(i.ID, 10), "token_name": i.Name, "project_id": strconv.FormatInt(in.ProjectID, 10), "node_id": strconv.FormatInt(in.ID, 10)}}
		if err == nil {
			store := *s
			store.AuditWrite = func(ctx context.Context, tx *sql.Tx) error {
				rec.Detail["node_id"] = strconv.FormatInt(in.ID, 10)
				rec.Result = oplog.ResultSuccess
				return logs.AppendTx(ctx, tx, rec)
			}
			value, err = t.call(ctx, &store, i, &in)
		}
		if err != nil || !t.write {
			rec.Result = oplog.ResultFailure
			if err == nil {
				rec.Result = oplog.ResultSuccess
			}
			auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			if e := logs.Append(auditCtx, rec); e != nil {
				return nil, errors.New("AUDIT_UNAVAILABLE")
			}
		}
		if err != nil {
			code := "PROJECT_OPERATION_FAILED"
			switch {
			case errors.Is(err, project.ErrConflict):
				code = "VERSION_OR_NAME_CONFLICT"
			case errors.Is(err, project.ErrInput):
				code = "INVALID_ARGUMENTS"
			case errors.Is(err, tenant.ErrForbidden):
				code = "FORBIDDEN"
			}
			return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: code}}}, nil
		}
		data, e := json.Marshal(value)
		if e != nil {
			return nil, e
		}
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: string(data)}}}, nil
	}
}

func New(s *project.Store, logs *oplog.Repository, origin string) http.Handler {
	public, _ := url.Parse(origin)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		origins := r.Header.Values("Origin")
		if public.Host != "" && !strings.EqualFold(public.Host, r.Host) || len(origins) > 1 || len(origins) == 1 && (origin == "" || !strings.EqualFold(origins[0], origin)) {
			http.Error(w, "invalid origin", http.StatusForbidden)
			return
		}
		secret, err := mcp.BearerToken(r.Header)
		if err != nil {
			http.Error(w, "invalid MCP token", http.StatusUnauthorized)
			return
		}
		i, err := s.Authenticate(r.Context(), secret)
		if err != nil {
			http.Error(w, "invalid MCP token", http.StatusUnauthorized)
			return
		}
		descriptions, err := oaedit.ReadFragments(r.Context(), s.DB, "project_mcp")
		if err != nil {
			http.Error(w, "MCP 配置不可用", http.StatusServiceUnavailable)
			return
		}
		server := sdk.NewServer(&sdk.Implementation{Name: "wxcp-projects", Version: "1.0.0"}, nil)
		for _, t := range tools {
			if t.write && !i.Write {
				continue
			}
			desc := descriptions["project_"+t.name]
			if strings.TrimSpace(desc) == "" {
				http.Error(w, "请联系管理员补齐 MCP 配置", http.StatusServiceUnavailable)
				return
			}
			server.AddTool(&sdk.Tool{Name: t.name, Description: desc, InputSchema: t.schema()}, t.handler(s, logs, i, w.Header().Get("X-Request-ID")))
		}
		r.Body = http.MaxBytesReader(w, r.Body, 15<<20)
		stream := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, &sdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true, DisableLocalhostProtection: public.Host != ""})
		stream.ServeHTTP(w, r)
	})
}
