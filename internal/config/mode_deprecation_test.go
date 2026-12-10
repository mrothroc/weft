package config

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// writeRawConfigFixture writes a raw .weft/config.json under root with the given
// top-level keys. Retained from the (deleted) mode-downgrade suite because it
// is a generic config-file fixture builder, no longer tied to deployment mode.
func writeRawConfigFixture(t *testing.T, root string, raw map[string]any) {
	t.Helper()
	dir := filepath.Join(root, ".weft")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	data, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, configFileName), append(data, '\n'), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
}

// captureSlog redirects the default slog logger to an in-memory buffer for the
// duration of the test and resets the one-time mode-deprecation latch so the
// warning can be observed deterministically.
func captureSlog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	modeDeprecationWarned = sync.Once{}
	t.Cleanup(func() {
		slog.SetDefault(prev)
		modeDeprecationWarned = sync.Once{}
	})
	return &buf
}

// TestResolve_StaleModeKey_LoadsAndWarns pins the retirement contract: a
// config.json that still carries a "mode" key loads WITHOUT error (the key is
// ignored) and Resolve surfaces a one-time deprecation warning naming the key.
func TestResolve_StaleModeKey_LoadsAndWarns(t *testing.T) {
	buf := captureSlog(t)
	setTestHome(t)
	project := t.TempDir()
	writeRawConfigFixture(t, project, map[string]any{
		"mode":    "cloud",
		"process": "software-engineering",
	})

	resolved, err := Resolve(project)
	if err != nil {
		t.Fatalf("Resolve must not error on a stale mode key: %v", err)
	}
	if resolved.Scope != ScopeProject {
		t.Fatalf("Scope = %q, want %q", resolved.Scope, ScopeProject)
	}
	// The retired key must not leak back into the resolved deployment policy.
	if resolved.Mode != "" {
		t.Fatalf("resolved.Mode = %q, want empty (deployment mode retired)", resolved.Mode)
	}
	// Non-mode config must still load normally.
	if resolved.Process != "software-engineering" {
		t.Fatalf("Process = %q, want software-engineering", resolved.Process)
	}

	log := buf.String()
	if !strings.Contains(log, "mode") {
		t.Fatalf("expected a deprecation warning mentioning the mode key; got: %s", log)
	}
	if !strings.Contains(log, "deprecated") || !strings.Contains(log, "ignored") {
		t.Fatalf("warning must say the key is deprecated and ignored; got: %s", log)
	}
}

// TestResolve_StaleModeKey_WarnsOnce verifies the warning is emitted at most
// once per process even across multiple Resolve calls observing the key.
func TestResolve_StaleModeKey_WarnsOnce(t *testing.T) {
	buf := captureSlog(t)
	setTestHome(t)
	project := t.TempDir()
	writeRawConfigFixture(t, project, map[string]any{"mode": "local"})

	for i := 0; i < 3; i++ {
		if _, err := Resolve(project); err != nil {
			t.Fatalf("Resolve #%d: %v", i, err)
		}
	}

	if got := strings.Count(buf.String(), "is deprecated and ignored"); got != 1 {
		t.Fatalf("deprecation warning emitted %d times, want exactly 1", got)
	}
}

// TestResolve_NoModeKey_NoWarning ensures clean configs do not emit the notice.
func TestResolve_NoModeKey_NoWarning(t *testing.T) {
	buf := captureSlog(t)
	setTestHome(t)
	project := t.TempDir()
	writeRawConfigFixture(t, project, map[string]any{"process": "software-engineering"})

	if _, err := Resolve(project); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if strings.Contains(buf.String(), "is deprecated and ignored") {
		t.Fatalf("unexpected deprecation warning for a mode-free config: %s", buf.String())
	}
}

// --- read-count invariants (rewritten without deployment mode) ---

func installReadCounter(t *testing.T) func(string) int {
	t.Helper()

	var mu sync.Mutex
	counts := make(map[string]int)
	previous := readFileFn
	readFileFn = func(path string) ([]byte, error) {
		mu.Lock()
		counts[path]++
		mu.Unlock()
		return previous(path)
	}
	t.Cleanup(func() {
		readFileFn = previous
	})

	return func(path string) int {
		mu.Lock()
		defer mu.Unlock()
		return counts[path]
	}
}

func TestResolveReadCount_ProjectPathReadsEachTierOnce(t *testing.T) {
	countFor := installReadCounter(t)
	home := setTestHome(t)
	reviewRoot := filepath.Join(t.TempDir(), "allowed")
	writeRawConfigFixture(t, home, map[string]any{
		"review_roots": []string{reviewRoot},
	})
	project := t.TempDir()
	writeRawConfigFixture(t, project, map[string]any{})

	resolved, err := Resolve(project)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if len(resolved.ReviewRoots) != 1 || resolved.ReviewRoots[0] != reviewRoot {
		t.Fatalf("ReviewRoots = %v, want [%q]", resolved.ReviewRoots, reviewRoot)
	}

	userPath := filepath.Join(home, ".weft", configFileName)
	projectPath := filepath.Join(project, ".weft", configFileName)
	if got := countFor(userPath); got != 1 {
		t.Fatalf("user config reads = %d, want 1", got)
	}
	if got := countFor(projectPath); got != 1 {
		t.Fatalf("project config reads = %d, want 1", got)
	}
}

func TestResolveReadCount_UserFallbackReadsHomeOnce(t *testing.T) {
	countFor := installReadCounter(t)
	home := setTestHome(t)
	writeRawConfigFixture(t, home, map[string]any{"process": "software-engineering"})

	resolved, err := Resolve("")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if resolved.Scope != ScopeUser {
		t.Fatalf("Scope = %q, want %q", resolved.Scope, ScopeUser)
	}

	userPath := filepath.Join(home, ".weft", configFileName)
	if got := countFor(userPath); got != 1 {
		t.Fatalf("user config reads = %d, want 1", got)
	}
}

func TestResolveReadCount_AbsentUserFileAttemptedAtMostOnce(t *testing.T) {
	countFor := installReadCounter(t)
	home := setTestHome(t)
	project := t.TempDir()
	writeRawConfigFixture(t, project, map[string]any{})

	resolved, err := Resolve(project)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if resolved.Scope != ScopeProject {
		t.Fatalf("Scope = %q, want %q", resolved.Scope, ScopeProject)
	}

	userPath := filepath.Join(home, ".weft", configFileName)
	projectPath := filepath.Join(project, ".weft", configFileName)
	if got := countFor(userPath); got > 1 {
		t.Fatalf("user config reads = %d, want at most 1", got)
	}
	if got := countFor(projectPath); got != 1 {
		t.Fatalf("project config reads = %d, want 1", got)
	}
}

// TestResolveUnprobeableProjectPathFallsBackToUserTier pins the historical
// existence-probe semantics: a project path whose config cannot even be
// stat-ed (here .weft is a regular file, so the read fails with ENOTDIR)
// falls back to the user tier instead of failing Resolve.
func TestResolveUnprobeableProjectPathFallsBackToUserTier(t *testing.T) {
	home := setTestHome(t)
	writeRawConfigFixture(t, home, map[string]any{"process": "software-engineering"})

	project := t.TempDir()
	if err := os.WriteFile(filepath.Join(project, ".weft"), []byte("not a directory"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	resolved, err := Resolve(project)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if resolved.Scope != ScopeUser {
		t.Fatalf("Scope = %q, want %q", resolved.Scope, ScopeUser)
	}
}
