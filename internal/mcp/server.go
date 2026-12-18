package mcp

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/idgen"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type identityKey struct{}

type ToolsDependencies struct {
	Tokens       TokenAuthenticator
	PublicOrigin func(context.Context) (string, error)
	tools        []toolDefinition
	audit        callAudit
	descriptions func(context.Context) (map[string]string, error)
}

type toolDefinition struct {
	name, descriptionKey string
	permission           uint32
	schema               any
	run                  func(context.Context, json.RawMessage, writeAudit) (any, error)
}

func NewPlatformHandler(tokens TokenAuthenticator, agents AgentConfigs, models ModelCatalog, db *sql.DB, ids *idgen.Generator, publicOrigin func(context.Context) (string, error)) http.Handler {
	return NewServer(ToolsDependencies{Tokens: tokens, PublicOrigin: publicOrigin, tools: aiConfigTools(agents, models), descriptions: func(ctx context.Context) (map[string]string, error) { return oaedit.ReadFragments(ctx, db, "mcp") }, audit: newCallAudit(db, ids)})
}

func NewServer(deps ToolsDependencies) http.Handler {
	registry := make(map[string]toolDefinition, len(deps.tools))
	for _, tool := range deps.tools {
		registry[tool.name] = tool
	}
	servers := make(map[uint32]*sdk.Server)
	for mask := uint32(0); mask <= knownPermissions; mask++ {
		if !validPermissions(mask) {
			continue
		}
		s := sdk.NewServer(&sdk.Implementation{Name: "wxcp-agent-mcp", Version: "1.0.0"}, nil)
		s.AddReceivingMiddleware(func(next sdk.MethodHandler) sdk.MethodHandler {
			return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
				if method == "tools/call" {
					if call, ok := req.(*sdk.CallToolRequest); ok && call.Params != nil {
						id, _ := ctx.Value(identityKey{}).(TokenIdentity)
						tool, found := registry[call.Params.Name]
						if !found || id.Permissions&tool.permission == 0 {
							name := tool.name
							if !found {
								name = "unknown_tool"
							}
							if deps.audit != nil {
								requestID, _ := ctx.Value(requestIDKey{}).(string)
								if err := deps.audit(ctx, nil, callRecord{TokenID: id.TokenID, ActorID: id.OwnerID, ToolName: name, RequestID: requestID, ResultCode: "FORBIDDEN"}); err != nil {
									return toolResult("TEMPORARILY_UNAVAILABLE", "服务暂时不可用，请稍后重试", nil), nil
								}
							}
							return toolResult("FORBIDDEN", "无权调用该工具", nil), nil
						}
					}
				}
				result, err := next(ctx, method, req)
				if method == "tools/list" && deps.descriptions != nil && err == nil {
					descriptions, err := deps.descriptions(ctx)
					if err != nil {
						return nil, errors.New("工具说明加载失败，请联系管理员")
					}
					list := result.(*sdk.ListToolsResult)
					for i, tool := range list.Tools {
						copy := *tool
						key := registry[tool.Name].descriptionKey
						copy.Description = descriptions[key]
						if strings.TrimSpace(copy.Description) == "" {
							return nil, errors.New("请联系管理员补齐工具说明 " + key)
						}
						list.Tools[i] = &copy
					}
				}
				return result, err
			}
		})
		for _, def := range deps.tools {
			if mask&def.permission == 0 {
				continue
			}
			schema := def.schema
			if schema == nil {
				schema = map[string]any{"type": "object"}
			}
			s.AddTool(&sdk.Tool{Name: def.name, InputSchema: schema}, deps.handler(def))
		}
		servers[mask] = s
	}
	stream := sdk.NewStreamableHTTPHandler(func(r *http.Request) *sdk.Server {
		id, _ := r.Context().Value(identityKey{}).(TokenIdentity)
		return servers[id.Permissions]
	}, &sdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true,
		// CheckOrigin validates the external Host before each request reaches the SDK.
		DisableLocalhostProtection: true,
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Add("Vary", "Origin")
		if !CheckOrigin(w, r, deps.PublicOrigin) {
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Accept, MCP-Protocol-Version, MCP-Session-Id, Last-Event-ID")
			w.Header().Set("Access-Control-Expose-Headers", "MCP-Session-Id, MCP-Protocol-Version, WWW-Authenticate")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		secret, err := BearerToken(r.Header)
		if err != nil || deps.Tokens == nil {
			unauthorized(w)
			return
		}
		id, err := deps.Tokens.Authenticate(r.Context(), secret)
		if err != nil && !errors.Is(err, ErrUnauthenticated) {
			http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		if err != nil || !validPermissions(id.Permissions) {
			unauthorized(w)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 128<<10)
		ctx := context.WithValue(r.Context(), identityKey{}, id)
		requestID := w.Header().Get("X-Request-ID")
		if len(requestID) > 64 {
			requestID = ""
		}
		ctx = context.WithValue(ctx, requestIDKey{}, requestID)
		stream.ServeHTTP(w, r.WithContext(ctx))
	})
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="wxcp-agent-mcp"`)
	http.Error(w, "invalid MCP token", http.StatusUnauthorized)
}

func (d ToolsDependencies) handler(def toolDefinition) sdk.ToolHandler {
	return func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		id, _ := ctx.Value(identityKey{}).(TokenIdentity)
		if id.Permissions&def.permission == 0 {
			return toolResult("FORBIDDEN", "无权调用该工具", nil), nil
		}
		start := time.Now()
		requestID, _ := ctx.Value(requestIDKey{}).(string)
		record := callRecord{TokenID: id.TokenID, ActorID: id.OwnerID, ToolName: def.name, RequestID: requestID}
		var recorded bool
		audit := func(tx SQLExecutor, objectID int64) error {
			if d.audit == nil {
				return errAuditUnavailable
			}
			event := record
			event.ObjectID = &objectID
			event.ResultCode = "SUCCESS"
			event.DurationMS = time.Since(start).Milliseconds()
			if err := d.audit(ctx, tx, event); err != nil {
				return err
			}
			recorded = true
			return nil
		}
		value, err := def.run(ctx, req.Params.Arguments, audit)
		code, message := toolError(err)
		if err == nil && def.permission != MCPReadPermission && !recorded {
			code, message = toolError(errAuditUnavailable)
		}
		if (err != nil || !recorded) && d.audit != nil {
			record.ResultCode, record.DurationMS = code, time.Since(start).Milliseconds()
			if auditErr := d.audit(ctx, nil, record); auditErr != nil {
				code, message = toolError(auditErr)
			}
		}
		if code != "SUCCESS" {
			value = nil
		}
		return toolResult(code, message, value), nil
	}
}

func toolResult(code, message string, data any) *sdk.CallToolResult {
	value := struct {
		Code    string `json:"code"`
		Message string `json:"message,omitempty"`
		Data    any    `json:"data"`
	}{code, message, data}
	text, err := json.Marshal(value)
	if err != nil {
		return toolResult("TEMPORARILY_UNAVAILABLE", "服务暂时不可用，请稍后重试", nil)
	}
	return &sdk.CallToolResult{StructuredContent: json.RawMessage(text), Content: []sdk.Content{&sdk.TextContent{Text: string(text)}}, IsError: code != "SUCCESS"}
}

// CheckOrigin reads the current site address on every request, including
// requests without a browser Origin. Reverse proxies must preserve Host.
func CheckOrigin(w http.ResponseWriter, r *http.Request, load func(context.Context) (string, error)) bool {
	value, err := load(r.Context())
	if err != nil {
		http.Error(w, "MCP 地址暂不可用", http.StatusServiceUnavailable)
		return false
	}
	u, err := url.Parse(value)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || value != u.Scheme+"://"+u.Host {
		http.Error(w, "请在管理端配置对应的站点地址", http.StatusServiceUnavailable)
		return false
	}
	if !strings.EqualFold(u.Host, r.Host) {
		http.Error(w, "invalid host", http.StatusForbidden)
		return false
	}
	origins := r.Header.Values("Origin")
	if len(origins) > 1 || len(origins) == 1 && !strings.EqualFold(origins[0], value) {
		http.Error(w, "invalid origin", http.StatusForbidden)
		return false
	}
	return true
}
