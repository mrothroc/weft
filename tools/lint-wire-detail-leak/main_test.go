package main

import (
	"os"
	"path/filepath"
	"testing"
)

func writeGo(t *testing.T, dir, rel, src string) string {
	t.Helper()
	full := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(full, []byte(src), 0o644); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
	return full
}

func TestHTTPArtifactOutsideTransportFires(t *testing.T) {
	dir := t.TempDir()
	writeGo(t, dir, "internal/pluginruntime/storageclient/client.go", `package storageclient
func code() string { return "HTTP_404" }
`)
	var got []finding
	walk(t, dir, &got)
	if len(got) != 1 || got[0].rule != "http-artifact" {
		t.Fatalf("want one http-artifact finding, got %+v", got)
	}
}

func TestHTTPArtifactInsideTransportAllowed(t *testing.T) {
	dir := t.TempDir()
	writeGo(t, dir, "internal/plugin/transport_http.go", `package plugin
import "fmt"
func code(s int) string { return fmt.Sprintf("HTTP_%d", s) }
`)
	var got []finding
	walk(t, dir, &got)
	if len(got) != 0 {
		t.Fatalf("HTTP_* inside the transport package must be allowed, got %+v", got)
	}
}

func TestModelAsBinaryInStdioFires(t *testing.T) {
	dir := t.TempDir()
	writeGo(t, dir, "internal/executor/stdio/executor.go", `package stdio
type cfg struct{ Model string }
func spawn(c cfg) string { return c.Model }
`)
	var got []finding
	walk(t, dir, &got)
	if len(got) != 1 || got[0].rule != "model-as-binary" {
		t.Fatalf("want one model-as-binary finding, got %+v", got)
	}
}

func TestModelAsBinaryEscapeToken(t *testing.T) {
	dir := t.TempDir()
	writeGo(t, dir, "internal/executor/stdio/executor.go", `package stdio
type cfg struct{ Model string }
func spawn(c cfg) string { return c.Model } // weft:allow-wire-detail deprecated shim
`)
	var got []finding
	walk(t, dir, &got)
	if len(got) != 0 {
		t.Fatalf("escape token must suppress the finding, got %+v", got)
	}
}

func TestModelOutsideStdioIgnored(t *testing.T) {
	dir := t.TempDir()
	writeGo(t, dir, "internal/executor/registry.go", `package executor
type C struct{ Model string }
func use(c C) string { return c.Model }
`)
	var got []finding
	walk(t, dir, &got)
	if len(got) != 0 {
		t.Fatalf("Model reads outside the stdio package must be ignored, got %+v", got)
	}
}

// walk is a test helper that runs scanFile across a temp tree, mirroring main's
// traversal rules (skip tests/generated/vendor/tools).
func walk(t *testing.T, root string, out *[]finding) {
	t.Helper()
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		if filepath.Ext(path) != ".go" {
			return nil
		}
		// Make the path repo-root-relative-ish so the in-transport/in-stdio
		// prefix checks match (they look for the package dir substring).
		fs, err := scanFile(path)
		if err != nil {
			return err
		}
		*out = append(*out, fs...)
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
}
