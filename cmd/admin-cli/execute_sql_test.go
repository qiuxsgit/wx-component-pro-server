package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestExecuteSQLCountDoesNotLoadConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "release.sql")
	if err := os.WriteFile(path, []byte("-- ignored;\nSELECT 'one;two'; SELECT 2;"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ENV_FILE", filepath.Join(t.TempDir(), "missing.env"))
	var out bytes.Buffer
	if err := executeSQL(context.Background(), []string{"--file", path, "--count"}, &out); err != nil || out.String() != "2\n" {
		t.Fatalf("got %q, %v", &out, err)
	}
}

func TestExecuteSQLRequiresFile(t *testing.T) {
	if err := executeSQL(context.Background(), nil, &bytes.Buffer{}); err == nil {
		t.Fatal("execute-sql accepted a missing --file")
	}
}
