package oaedit

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestDocumentBaselineAcceptanceIsExplicit(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate test source")
	}
	acceptancePath := filepath.Join(filepath.Dir(file), "document_baseline_test.go")
	source, err := os.ReadFile(acceptancePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(source), "//go:build acceptance && integration\n") {
		t.Fatal("document baseline acceptance must remain explicitly build-tagged")
	}
	t.Log("document baseline acceptance is build-tagged; run: go test -tags 'acceptance integration' ./internal/oaedit -run 'TestDocumentBaseline'")
}
