package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"strconv"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

func pricingTools(models ModelCatalog) []toolDefinition {
	return []toolDefinition{
		defineTool("list_model_billing", "mcp_list_model_billing", MCPReadPermission, nil, nil, func(ctx context.Context, _ arguments, _ writeAudit) (any, error) {
			items, err := models.ListModelBilling(ctx)
			return map[string]any{"items": items}, err
		}),
		defineTool("upsert_model_billing", "mcp_upsert_model_billing", MCPWritePermission, map[string]any{
			"provider_name": argType("string"), "model": argType("string"), "model_name": argType("string"), "markup": argType("string"),
			"image_adapter": map[string]any{"type": "string", "enum": []string{"", "openai", "seedream", "toapis"}},
		}, []string{"provider_name", "model", "markup"}, func(ctx context.Context, in arguments, audit writeAudit) (any, error) {
			name, err := requiredName(in, "provider_name")
			if err != nil {
				return nil, err
			}
			var input oaedit.ModelBillingInput
			if input.Model, err = requiredName(in, "model"); err != nil {
				return nil, err
			}
			if input.Markup, err = requiredName(in, "markup"); err != nil {
				return nil, err
			}
			if input.Name, _, err = field[string](in, "model_name"); err != nil {
				return nil, err
			}
			if adapter, ok, err := field[string](in, "image_adapter"); err != nil {
				return nil, err
			} else if ok {
				input.ImageAdapter = &adapter
			}
			providers, err := models.Providers(ctx)
			if err != nil {
				return nil, err
			}
			for _, p := range providers {
				if p.Name == name {
					input.ProviderID = p.ID
					return models.SaveModelBillingAudited(ctx, input, txAudit(audit))
				}
			}
			return nil, oaedit.ErrProviderNotFound
		}),
		defineTool("list_model_prices", "mcp_list_model_prices", MCPReadPermission, map[string]any{"model_id": argType("string")}, nil, func(ctx context.Context, in arguments, _ writeAudit) (any, error) {
			id, ok, err := field[string](in, "model_id")
			if err != nil {
				return nil, err
			}
			var filter int64
			if ok {
				filter, err = strconv.ParseInt(id, 10, 64)
				if err != nil || filter <= 0 {
					return nil, errInvalidArguments
				}
			}
			prices, err := models.ListPrices(ctx)
			if err != nil {
				return nil, err
			}
			items := make([]oaedit.PriceVersion, 0)
			for _, price := range prices {
				if filter == 0 || price.ModelID == filter {
					items = append(items, price)
				}
			}
			return map[string]any{"items": items}, nil
		}),
		defineTool("upsert_model_price", "mcp_upsert_model_price", MCPWritePermission, priceProperties(), []string{"model_id", "meter", "effective_at", "enabled"}, func(ctx context.Context, in arguments, audit writeAudit) (any, error) {
			var id int64
			if text, ok, err := field[string](in, "id"); err != nil {
				return nil, err
			} else if ok {
				id, err = strconv.ParseInt(text, 10, 64)
				if err != nil || id == 0 {
					return nil, errInvalidArguments
				}
				delete(in, "id")
			}
			if _, ok, err := field[bool](in, "enabled"); err != nil || !ok {
				return nil, errInvalidArguments
			}
			raw, err := json.Marshal(in)
			if err != nil {
				return nil, errInvalidArguments
			}
			var price oaedit.PriceInput
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.DisallowUnknownFields()
			if decoder.Decode(&price) != nil || price.Meter == "" || price.ModelID <= 0 || price.EffectiveAt.IsZero() {
				return nil, errInvalidArguments
			}
			saved, err := models.SavePriceAudited(ctx, id, price, txAudit(audit))
			if err != nil {
				return nil, err
			}
			// Current status is computed by ListPrices against all effective versions.
			return struct {
				ID int64 `json:"id,string"`
				oaedit.PriceInput
			}{saved.ID, saved.PriceInput}, nil
		}),
		defineTool("get_image_model", "mcp_get_image_model", MCPReadPermission, nil, nil, func(ctx context.Context, _ arguments, _ writeAudit) (any, error) {
			return imageOptions(ctx, models)
		}),
		defineTool("set_image_model", "mcp_set_image_model", MCPWritePermission, map[string]any{"model_id": map[string]any{"type": []string{"string", "null"}}}, []string{"model_id"}, func(ctx context.Context, in arguments, audit writeAudit) (any, error) {
			var id *int64
			raw, ok := in["model_id"]
			if !ok || len(in) != 1 {
				return nil, errInvalidArguments
			}
			if string(raw) != "null" {
				text, err := requiredName(in, "model_id")
				if err != nil {
					return nil, err
				}
				n, err := strconv.ParseInt(text, 10, 64)
				if err != nil || n <= 0 {
					return nil, errInvalidArguments
				}
				id = &n
			}
			if err := models.SaveImageModelAudited(ctx, id, txAudit(audit)); err != nil {
				return nil, err
			}
			return imageSelection{ModelID: id}, nil
		}),
	}
}

type imageSelection struct {
	ModelID *int64 `json:"model_id,string"`
}

type imageChoice struct {
	oaedit.ModelBilling
	PriceID   int64             `json:"price_id,string,omitempty"`
	Meter     oaedit.PriceMeter `json:"meter,omitempty"`
	Available bool              `json:"available"`
	Reason    string            `json:"reason,omitempty"`
}

func imageOptions(ctx context.Context, models ModelCatalog) (any, error) {
	id, err := models.ImageModelID(ctx)
	if err != nil {
		return nil, err
	}
	billing, err := models.ListModelBilling(ctx)
	if err != nil {
		return nil, err
	}
	providers, err := models.Providers(ctx)
	if err != nil {
		return nil, err
	}
	prices, err := models.ListPrices(ctx)
	if err != nil {
		return nil, err
	}
	keys := make(map[int64]bool)
	for _, p := range providers {
		keys[p.ID] = p.KeyConfigured
	}
	current := make(map[int64]*oaedit.PriceVersion)
	for i := range prices {
		if prices[i].IsCurrent {
			current[prices[i].ModelID] = &prices[i]
		}
	}
	items := make([]imageChoice, 0)
	now := time.Now()
	for _, m := range billing {
		price := current[m.ID]
		option := imageChoice{ModelBilling: m}
		if price != nil {
			option.PriceID = price.ID
			option.Meter = price.Meter
		}
		if !keys[m.ProviderID] {
			option.Reason = "missing_key"
		} else {
			option.Reason = m.ImagePriceIssue(price, now)
		}
		option.Available = option.Reason == ""
		items = append(items, option)
	}
	return struct {
		imageSelection
		Items []imageChoice `json:"items"`
	}{imageSelection{id}, items}, nil
}

func priceProperties() map[string]any {
	rates := func() map[string]any {
		fields := map[string]any{}
		for _, key := range []string{"input_miss_cost", "input_hit_cost", "output_cost", "first_image_cost", "input_image_cost", "output_image_cost", "text_input_cost", "image_input_cost", "cached_text_input_cost", "cached_image_input_cost", "text_output_cost", "image_output_cost"} {
			fields[key] = argType("string")
		}
		return fields
	}
	array := func(fields map[string]any) map[string]any {
		return map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": fields, "additionalProperties": false}}
	}
	props := rates()
	for _, key := range []string{"id", "model_id", "effective_at", "service_tier", "remark"} {
		props[key] = argType("string")
	}
	props["enabled"] = argType("boolean")
	props["meter"] = map[string]any{"type": "string", "enum": []string{"text_token", "image_count", "image_token"}}
	props["rated_at"] = map[string]any{"type": "string", "enum": []string{"start", "finish"}}
	tiers, windows := rates(), rates()
	for _, key := range []string{"weekdays", "start_min", "end_min"} {
		tiers[key] = argType("integer")
		windows[key] = argType("integer")
	}
	windows["remark"] = argType("string")
	tiers["date"], tiers["service_tier"] = argType("string"), argType("string")
	for _, key := range []string{"input", "output", "pixels"} {
		tiers[key] = map[string]any{"type": "object", "properties": map[string]any{"min": argType("integer"), "max": argType("integer")}, "additionalProperties": false}
	}
	props["tiers"], props["windows"] = array(tiers), array(windows)
	props["image_limits"] = array(map[string]any{"width": argType("integer"), "height": argType("integer"), "quality": argType("string"), "input_tokens": argType("integer"), "output_tokens": argType("integer")})
	return props
}
