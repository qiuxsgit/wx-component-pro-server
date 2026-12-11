//go:build acceptance && integration

package oaedit

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDocumentBaselineParsersRejectMalformedMetadata(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name string
		body string
	}{
		{"front matter missing colon", "---\nname only\nkind: persona\n---\nbody"},
		{"front matter unknown key", "---\nname: x\nkind: persona\nextra: y\n---\nbody"},
		{"front matter duplicate key", "---\nname: x\nname: y\nkind: persona\n---\nbody"},
		{"front matter empty value", "---\nname:\nkind: persona\n---\nbody"},
		{"front matter invalid kind", "---\nname: x\nkind: nope\n---\nbody"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(dir, "resource.md")
			if err := os.WriteFile(path, []byte(tc.body), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := readMarkdownResource(path); err == nil {
				t.Fatal("readMarkdownResource accepted malformed front matter")
			}
		})
	}

	yamlCases := []string{
		"name: x\nrole: write\n provider_name: p\nmodel: m\nmodel_name: m\npersona_name: p\nwork_name: w\nrule_names:\n  - r\nskill_names:\n  - s\nenabled: true\n",
		"name: x\nrole: write\nprovider_name: p\nmodel: m\nmodel_name: m\npersona_name: p\nwork_name: w\nrule_names:\n  - r\nskill_names:\n  - s\nenabled: true\nunknown: x\n",
		"name: x\nrole: write\nprovider_name: p\nmodel: m\nmodel_name: m\npersona_name: p\nwork_name: w\nrule_names:\n  - r\nskill_names:\n  - s\nenabled: true\nname: y\n",
		"name: x\nrole: write\nprovider_name: p\nmodel: m\nmodel_name: m\npersona_name: p\nwork_name: w\nrule_names:\n - r\nskill_names:\n  - s\nenabled: true\n",
	}
	for i, body := range yamlCases {
		t.Run("yaml malformed "+string(rune('a'+i)), func(t *testing.T) {
			path := filepath.Join(dir, "agent.yaml")
			if err := os.WriteFile(path, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := readAgentYAML(path); err == nil {
				t.Fatal("readAgentYAML accepted malformed YAML")
			}
		})
	}
}
