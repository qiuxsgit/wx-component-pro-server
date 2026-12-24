package mcp

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestAIConfigArguments(t *testing.T) {
	patch, version, err := decodeAgentPatch(json.RawMessage(`{"name":"editor","expected_version":3,"enabled":true,"expected_active_id":null,"rule_names":[],"future_field":9}`))
	if err != nil {
		t.Fatal(err)
	}
	if version == nil || *version != 3 || !patch.Enabled || !patch.ExpectedActiveIDPresent || patch.ExpectedActiveID != nil || !patch.RuleNamesPresent || len(patch.RuleNames) != 0 || patch.SkillNamesPresent {
		t.Fatalf("lost patch field presence: %+v", patch)
	}
	for _, body := range []string{`{"name":"editor","enabled":true}`, `{"name":"editor","model":null}`, `{"name":"editor","rule_names":[null]}`, `{"name":"editor","expected_version":3,"future_field":1}`} {
		if _, _, err := decodeAgentPatch(json.RawMessage(body)); !errors.Is(err, errInvalidArguments) {
			t.Fatalf("accepted invalid patch: %s", body)
		}
	}
}

func TestAIConfigToolRegistry(t *testing.T) {
	counts := map[string]int{}
	names := map[string]bool{}
	for _, def := range aiConfigTools(nil, nil) {
		counts[def.permission]++
		if names[def.name] {
			t.Fatalf("duplicate tool %s", def.name)
		}
		names[def.name] = true
	}
	if counts[readAI] != 20 || counts[readPricing] != 2 || counts[readImage] != 1 || counts[writeAI] != 9 || counts[writePricing] != 2 || counts[writeImage] != 1 || counts[deleteAI] != 4 || names["delete_ai_agent"] || !names["upsert_ai_tool"] || names["delete_ai_output"] {
		t.Fatalf("wrong tool inventory: %v", counts)
	}
}
