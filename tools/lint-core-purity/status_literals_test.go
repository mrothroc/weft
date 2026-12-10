package main

import (
	"os"
	"path/filepath"
	"testing"
)

// writeTempFileNested writes contents to <dir>/<relDir>/<name> and returns the
// temp root, so the file's path contains the given package-path fragment. This
// is required for the scoped-status-literal check, which only fires on files
// whose path is under core/process or internal/daemon/scheduler.
func writeTempFileNested(t *testing.T, relDir, name, contents string) string {
	t.Helper()
	root := t.TempDir()
	full := filepath.Join(root, filepath.FromSlash(relDir))
	if err := os.MkdirAll(full, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(full, name), []byte(contents), 0o644); err != nil {
		t.Fatalf("write temp file: %v", err)
	}
	return root
}

// TestWalker_ScopedStatusLiteral_NameInferenceInScheduler_Fails proves the
// guard that keeps ClaimableStates()/TerminalStates() neutral: a reintroduced
// SDLC status-name switch inside a function body in internal/daemon/scheduler
// fails the lint.
func TestWalker_ScopedStatusLiteral_NameInferenceInScheduler_Fails(t *testing.T) {
	src := `package scheduler

func classify(name string) string {
	switch name {
	case "cancelled", "failed":
		return "bad"
	}
	return "ok"
}
`
	dir := writeTempFileNested(t, "internal/daemon/scheduler", "leak.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	names := map[string]bool{}
	for _, v := range got {
		if v.kind == "forbidden-scoped-status-literal" {
			names[v.name] = true
		}
	}
	for _, want := range []string{"cancelled", "failed"} {
		if !names[want] {
			t.Errorf("expected forbidden-scoped-status-literal for %q, got %+v", want, got)
		}
	}
}

// TestWalker_ScopedStatusLiteral_NameInferenceInCoreProcess_Fails proves the
// guard fires for a status-name comparison reintroduced in core/process.
func TestWalker_ScopedStatusLiteral_NameInferenceInCoreProcess_Fails(t *testing.T) {
	src := `package process

func isClaimable(name string) bool {
	return name == "claimed"
}
`
	dir := writeTempFileNested(t, "core/process", "leak.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	found := false
	for _, v := range got {
		if v.kind == "forbidden-scoped-status-literal" && v.name == "claimed" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected forbidden-scoped-status-literal for \"claimed\", got %+v", got)
	}
}

// TestWalker_ScopedStatusLiteral_OutsideScope_Passes proves the guard is
// narrowly scoped: the same status-name literals are allowed in production code
// OUTSIDE core/process and internal/daemon/scheduler (e.g. the plugin's
// status→role mapping legitimately names these statuses).
func TestWalker_ScopedStatusLiteral_OutsideScope_Passes(t *testing.T) {
	src := `package weftlocal

func mapStatus(s string) bool {
	return s == "completed" || s == "cancelled" || s == "deployed"
}
`
	dir := writeTempFileNested(t, "plugins/weft-local", "mapping.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	for _, v := range got {
		if v.kind == "forbidden-scoped-status-literal" {
			t.Fatalf("did not expect scoped-status-literal violation outside scope, got %+v", v)
		}
	}
}

// TestWalker_ScopedStatusLiteral_TestFileExcluded proves status-name literals in
// scheduler/process TEST files are allowed (fixtures use them as workflow data).
func TestWalker_ScopedStatusLiteral_TestFileExcluded(t *testing.T) {
	src := `package scheduler

func helper() string { return "completed" }
`
	dir := writeTempFileNested(t, "internal/daemon/scheduler", "fixture_test.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	for _, v := range got {
		if v.kind == "forbidden-scoped-status-literal" {
			t.Fatalf("did not expect scoped-status-literal violation in _test.go, got %+v", v)
		}
	}
}
