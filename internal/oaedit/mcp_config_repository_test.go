package oaedit

import "testing"

func TestNormalizeAssetContent(t *testing.T) {
	got, err := normalizeAssetContent(" \r\n 甲\r乙 \n ")
	if err != nil {
		t.Fatal(err)
	}
	if got != "甲\n乙" {
		t.Fatalf("normalized content = %q", got)
	}
}

func TestAgentPatchPresenceDistinguishesEmptyValues(t *testing.T) {
	patch := AgentPatch{RuleNamesPresent: true, RuleNames: []string{}}
	if !patch.RuleNamesPresent || patch.RuleNames == nil {
		t.Fatal("explicit empty rule list must remain present")
	}
	if (AgentPatch{}).RuleNamesPresent {
		t.Fatal("omitted rule list must remain absent")
	}
}
