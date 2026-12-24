package mcp

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

var errInvalidArguments = errors.New("请检查工具参数")

type AgentConfigs interface {
	List(context.Context) (oaedit.AgentList, error)
	ListAssets(context.Context, string) ([]oaedit.AgentAsset, error)
	UpsertAssetAudited(context.Context, string, oaedit.AssetPatch, *int, oaedit.ConfigAudit) (oaedit.AssetUpsertResult, error)
	UpsertAgentAudited(context.Context, oaedit.AgentPatch, *int, oaedit.ConfigAudit) (oaedit.AgentSummary, error)
	DeleteAssetAudited(context.Context, string, string, int, oaedit.ConfigAudit) error
}

type ModelCatalog interface {
	ListModelBilling(context.Context) ([]oaedit.ModelBilling, error)
	ListPrices(context.Context) ([]oaedit.PriceVersion, error)
	ImageModelID(context.Context) (*int64, error)
	SaveModelBillingAudited(context.Context, oaedit.ModelBillingInput, oaedit.ConfigAudit) (oaedit.ModelBilling, error)
	SavePriceAudited(context.Context, int64, oaedit.PriceInput, oaedit.ConfigAudit) (oaedit.PriceVersion, error)
	SaveImageModelAudited(context.Context, *int64, oaedit.ConfigAudit) error
	Providers(context.Context) ([]oaedit.Provider, error)
	ProviderModels(context.Context, int64) ([]oaedit.UpstreamModel, error)
}

type arguments map[string]json.RawMessage

func parseArguments(raw json.RawMessage) (arguments, error) {
	if len(raw) == 0 {
		return arguments{}, nil
	}
	var in arguments
	if err := json.Unmarshal(raw, &in); err != nil || in == nil {
		return nil, errInvalidArguments
	}
	return in, nil
}

func field[T any](in arguments, key string) (out T, present bool, err error) {
	raw, present := in[key]
	if present && (string(raw) == "null" || json.Unmarshal(raw, &out) != nil) {
		err = errInvalidArguments
	}
	return out, present, err
}

func requiredName(in arguments, key string) (string, error) {
	name, _, err := field[string](in, key)
	if err != nil || strings.TrimSpace(name) == "" {
		return "", errInvalidArguments
	}
	return strings.TrimSpace(name), nil
}

func expectedVersion(in arguments) (*int, error) {
	v, p, err := field[int](in, "expected_version")
	if err != nil || v < 0 {
		return nil, errInvalidArguments
	}
	if !p {
		return nil, nil
	}
	return &v, nil
}

func decodeAgentPatch(raw json.RawMessage) (oaedit.AgentPatch, *int, error) {
	var p oaedit.AgentPatch
	in, err := parseArguments(raw)
	if err != nil {
		return p, nil, err
	}
	p.Name, err = requiredName(in, "name")
	if err != nil {
		return p, nil, err
	}
	p.NamePresent = true
	v, err := expectedVersion(in)
	if err != nil {
		return p, nil, err
	}
	changed := false
	for _, f := range []struct {
		key     string
		value   *string
		present *bool
	}{
		{"role", &p.Role, &p.RolePresent}, {"provider_name", &p.ProviderName, &p.ProviderNamePresent}, {"model", &p.Model, &p.ModelPresent},
		{"model_name", &p.ModelName, &p.ModelNamePresent}, {"persona_name", &p.PersonaName, &p.PersonaNamePresent}, {"work_name", &p.WorkName, &p.WorkNamePresent},
	} {
		*f.value, *f.present, err = field[string](in, f.key)
		if err != nil {
			return p, nil, err
		}
		changed = changed || *f.present
	}
	for _, f := range []struct {
		key     string
		value   *[]string
		present *bool
	}{{"rule_names", &p.RuleNames, &p.RuleNamesPresent}, {"skill_names", &p.SkillNames, &p.SkillNamesPresent}} {
		var items []*string
		items, *f.present, err = field[[]*string](in, f.key)
		if err != nil {
			return p, nil, err
		}
		if *f.present {
			*f.value = make([]string, 0, len(items))
			for _, item := range items {
				if item == nil {
					return p, nil, errInvalidArguments
				}
				*f.value = append(*f.value, *item)
			}
			changed = true
		}
	}
	p.Enabled, p.EnabledPresent, err = field[bool](in, "enabled")
	if err != nil {
		return p, nil, err
	}
	if !changed && !p.EnabledPresent {
		return p, nil, errInvalidArguments
	}
	if active, exists := in["expected_active_id"]; exists {
		p.ExpectedActiveIDPresent = true
		if string(active) != "null" {
			text, _, err := field[string](in, "expected_active_id")
			if err != nil {
				return p, nil, err
			}
			id, err := strconv.ParseInt(text, 10, 64)
			if err != nil || id == 0 {
				return p, nil, errInvalidArguments
			}
			p.ExpectedActiveID = &id
		}
	}
	if p.EnabledPresent && !p.ExpectedActiveIDPresent {
		return p, nil, errInvalidArguments
	}
	return p, v, nil
}

func defineTool(name, descriptionKey string, mask uint32, properties map[string]any, required []string, run func(context.Context, arguments, writeAudit) (any, error)) toolDefinition {
	if properties == nil {
		properties = map[string]any{}
	}
	schema := map[string]any{"type": "object", "properties": properties}
	if len(required) > 0 {
		schema["required"] = required
	}
	return toolDefinition{name: name, descriptionKey: descriptionKey, permission: mask, schema: schema, run: func(ctx context.Context, raw json.RawMessage, audit writeAudit) (any, error) {
		in, err := parseArguments(raw)
		if err != nil {
			return nil, err
		}
		return run(ctx, in, audit)
	}}
}

func argType(kind string) map[string]string { return map[string]string{"type": kind} }

func txAudit(audit writeAudit) oaedit.ConfigAudit {
	return func(tx *sql.Tx, id int64) error { return audit(tx, id) }
}

func aiConfigTools(agents AgentConfigs, models ModelCatalog) []toolDefinition {
	nameArg := map[string]any{"name": argType("string")}
	var tools []toolDefinition
	for _, pair := range []struct{ singular, plural string }{{"persona", "personas"}, {"work", "works"}, {"rule", "rules"}, {"skill", "skills"}, {"common", "commons"}, {"output", "outputs"}, {"tool", "tools"}, {"scene", "scenes"}} {
		kind := pair.singular
		tools = append(tools,
			defineTool("list_ai_"+pair.plural, "mcp_list_asset", MCPReadPermission, nil, nil, func(ctx context.Context, _ arguments, _ writeAudit) (any, error) {
				items, err := agents.ListAssets(ctx, kind)
				if err != nil {
					return nil, err
				}
				summaries := make([]map[string]any, 0, len(items))
				for _, item := range items {
					runes := []rune(item.Content)
					if len(runes) > 120 {
						runes = runes[:120]
					}
					summaries = append(summaries, map[string]any{"name": item.Name, "kind": item.Kind, "version": item.Version, "updated_at": item.UpdatedAt, "references": item.References, "summary": string(runes)})
				}
				return map[string]any{"items": summaries}, nil
			}),
			defineTool("get_ai_"+kind, "mcp_get_asset", MCPReadPermission, nameArg, []string{"name"}, func(ctx context.Context, in arguments, _ writeAudit) (any, error) {
				name, err := requiredName(in, "name")
				if err != nil {
					return nil, err
				}
				items, err := agents.ListAssets(ctx, kind)
				if err != nil {
					return nil, err
				}
				for _, item := range items {
					if item.Name == name {
						return item, nil
					}
				}
				return nil, oaedit.ErrPromptNotFound
			}),
			defineTool("upsert_ai_"+kind, "mcp_upsert_asset", MCPWritePermission, map[string]any{"name": argType("string"), "content": argType("string"), "expected_version": argType("integer")}, []string{"name", "content"}, func(ctx context.Context, in arguments, audit writeAudit) (any, error) {
				name, err := requiredName(in, "name")
				if err != nil {
					return nil, err
				}
				content, present, err := field[string](in, "content")
				if err != nil || !present {
					return nil, errInvalidArguments
				}
				v, err := expectedVersion(in)
				if err != nil {
					return nil, err
				}
				out, err := agents.UpsertAssetAudited(ctx, kind, oaedit.AssetPatch{NamePresent: true, Name: name, ContentPresent: true, Content: content}, v, txAudit(audit))
				return out.Asset, err
			}),
		)
		if kind == "common" || kind == "output" || kind == "scene" || kind == "tool" {
			continue
		}
		tools = append(tools, defineTool("delete_ai_"+kind, "mcp_delete_asset", MCPDeletePermission, map[string]any{"name": argType("string"), "expected_version": argType("integer")}, []string{"name", "expected_version"}, func(ctx context.Context, in arguments, audit writeAudit) (any, error) {
			name, err := requiredName(in, "name")
			if err != nil {
				return nil, err
			}
			v, err := expectedVersion(in)
			if err != nil || v == nil {
				return nil, errInvalidArguments
			}
			return nil, agents.DeleteAssetAudited(ctx, kind, name, *v, txAudit(audit))
		}),
		)
	}
	array := map[string]any{"type": "array", "items": argType("string")}
	patchArgs := map[string]any{"expected_version": argType("integer"), "enabled": argType("boolean"), "rule_names": array, "skill_names": array, "expected_active_id": map[string]any{"type": []string{"string", "null"}}}
	for _, key := range []string{"name", "role", "provider_name", "model", "model_name", "persona_name", "work_name"} {
		patchArgs[key] = argType("string")
	}
	tools = append(tools,
		defineTool("list_ai_agents", "mcp_list_agents", MCPReadPermission, nil, nil, func(ctx context.Context, _ arguments, _ writeAudit) (any, error) {
			list, err := agents.List(ctx)
			if err != nil {
				return nil, err
			}
			items := make([]agentConfigView, 0, len(list.Items))
			if len(list.Items) != 0 {
				names, err := loadAssetNames(ctx, agents)
				if err != nil {
					return nil, err
				}
				for _, item := range list.Items {
					items = append(items, agentDetails(item, list.Roles, names))
				}
			}
			return map[string]any{"items": items, "roles": list.Roles}, nil
		}),
		defineTool("get_ai_agent", "mcp_get_agent", MCPReadPermission, nameArg, []string{"name"}, func(ctx context.Context, in arguments, _ writeAudit) (any, error) {
			name, err := requiredName(in, "name")
			if err != nil {
				return nil, err
			}
			list, err := agents.List(ctx)
			if err != nil {
				return nil, err
			}
			for _, item := range list.Items {
				if item.Name == name {
					names, err := loadAssetNames(ctx, agents)
					if err != nil {
						return nil, err
					}
					return agentDetails(item, list.Roles, names), nil
				}
			}
			return nil, oaedit.ErrAgentNotFound
		}),
		defineTool("upsert_ai_agent", "mcp_upsert_agent", MCPWritePermission, patchArgs, []string{"name"}, func(ctx context.Context, in arguments, audit writeAudit) (any, error) {
			raw, err := json.Marshal(in)
			if err != nil {
				return nil, err
			}
			patch, v, err := decodeAgentPatch(raw)
			if err != nil {
				return nil, err
			}
			return agents.UpsertAgentAudited(ctx, patch, v, txAudit(audit))
		}),
		defineTool("list_ai_providers", "mcp_list_providers", MCPReadPermission, nil, nil, func(ctx context.Context, _ arguments, _ writeAudit) (any, error) {
			providers, err := models.Providers(ctx)
			if err != nil {
				return nil, err
			}
			items := make([]map[string]any, 0, len(providers))
			for _, p := range providers {
				items = append(items, map[string]any{"name": p.Name, "key_configured": p.KeyConfigured})
			}
			return map[string]any{"items": items}, nil
		}),
		defineTool("list_ai_models", "mcp_list_models", MCPReadPermission, map[string]any{"provider_name": argType("string")}, []string{"provider_name"}, func(ctx context.Context, in arguments, _ writeAudit) (any, error) {
			name, err := requiredName(in, "provider_name")
			if err != nil {
				return nil, err
			}
			providers, err := models.Providers(ctx)
			if err != nil {
				return nil, err
			}
			for _, p := range providers {
				if p.Name == name {
					items, err := models.ProviderModels(ctx, p.ID)
					return map[string]any{"items": items}, err
				}
			}
			return nil, oaedit.ErrProviderNotFound
		}),
	)
	return append(tools, pricingTools(models)...)
}

type agentConfigView struct {
	oaedit.AgentSummary
	PersonaName string   `json:"persona_name"`
	WorkName    string   `json:"work_name"`
	RuleNames   []string `json:"rule_names"`
	SkillNames  []string `json:"skill_names"`
	ActiveID    *int64   `json:"active_id,string"`
}

func loadAssetNames(ctx context.Context, agents AgentConfigs) (map[string]string, error) {
	names := map[string]string{}
	for _, kind := range []string{"persona", "work", "rule", "skill"} {
		items, err := agents.ListAssets(ctx, kind)
		if err != nil {
			return nil, err
		}
		for _, asset := range items {
			names[strconv.FormatInt(asset.ID, 10)] = asset.Name
		}
	}
	return names, nil
}

func agentDetails(item oaedit.AgentSummary, roles []oaedit.AgentRoleStatus, names map[string]string) agentConfigView {
	view := agentConfigView{
		AgentSummary: item,
		PersonaName:  names[strconv.FormatInt(item.PersonaID, 10)],
		WorkName:     names[strconv.FormatInt(item.WorkID, 10)],
		RuleNames:    make([]string, 0, len(item.RuleIDs)),
		SkillNames:   make([]string, 0, len(item.SkillIDs)),
	}
	for _, role := range roles {
		if role.Role == item.Role {
			view.ActiveID = role.ActiveID
			break
		}
	}
	for _, id := range item.RuleIDs {
		view.RuleNames = append(view.RuleNames, names[id])
	}
	for _, id := range item.SkillIDs {
		view.SkillNames = append(view.SkillNames, names[id])
	}
	return view
}
