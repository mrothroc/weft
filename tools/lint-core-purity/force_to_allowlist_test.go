package main

import (
	"os"
	"path/filepath"
	"testing"
)

// Tests for the force-to-allowlist plugin-import tier. For the three exit-gate packages
// that are NOT in the 3110 hard-fail set — internal/cli, internal/pluginruntime,
// internal/sync — inline `// purity-allow:plugin-import:` markers are IGNORED so
// every exemption must live in an allowlist FILE the services-track exit gate
// can audit. These tests pin all three behaviors of the tier:
//   1. inline marker IGNORED inside the force set (the closed bypass),
//   2. allowlist FILE entry still exempts inside the force set,
//   3. inline marker still HONORED outside the force set.
// The Go/shell parity for the set itself is pinned by
// TestPending_ForceToAllowlistDirs_GoShellParity.

// TestWalker_ForceToAllowlist_InlineMarkerIgnored_pluginruntime is the NO-STUB
// proof: a forbidden plugins/weft-local import with an inline
// purity-allow:plugin-import marker and NO allowlist entry, in a force-to-
// allowlist package, must still report a violation. Before this tier, the
// inline marker silently exempted it and the exit gate never saw it.
func TestWalker_ForceToAllowlist_InlineMarkerIgnored_pluginruntime(t *testing.T) {
	dir := t.TempDir()
	pluginruntimeDir := filepath.Join(dir, "internal", "pluginruntime")
	if err := os.MkdirAll(pluginruntimeDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	src := `package pluginruntime

// purity-allow:plugin-import:KEEP-PERMANENT-COMPOSITION should be ignored in force-to-allowlist dirs
import _ "wefthq.dev/weft/plugins/weft-local/workflows"
`
	if err := os.WriteFile(filepath.Join(pluginruntimeDir, "fixture.go"), []byte(src), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	got, err := lintWithAllowlist(filepath.Join(dir, "internal", "pluginruntime"), dir, newAllowlistIndex())
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 violation despite inline plugin-import allow, got %d: %+v", len(got), got)
	}
	if got[0].kind != "forbidden-plugin-import" {
		t.Errorf("violation kind = %q, want forbidden-plugin-import", got[0].kind)
	}
	if got[0].allowlisted {
		t.Errorf("force-to-allowlist violation was marked allowlisted")
	}
}

// TestWalker_ForceToAllowlist_AllowlistFileEntryStillExempts_cli proves the
// sanctioned path: an allowlist FILE entry (the TEST-FIXTURE route the exit
// gate permits; SYNC-COMPOSITION was abolished when the dev-test sync was deleted) still exempts a
// plugin import in a force-to-allowlist package. Only inline markers are
// ignored; allowlist files are not.
func TestWalker_ForceToAllowlist_AllowlistFileEntryStillExempts_cli(t *testing.T) {
	dir := t.TempDir()
	cliDir := filepath.Join(dir, "internal", "cli")
	if err := os.MkdirAll(cliDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	src := `package cli

import _ "wefthq.dev/weft/plugins/weft-local/workflows"
`
	if err := os.WriteFile(filepath.Join(cliDir, "fixture.go"), []byte(src), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	idx := newAllowlistIndex()
	idx.keys["internal/cli/fixture.go:3:wefthq.dev/weft/plugins/weft-local/workflows"] = true
	got, err := lintWithAllowlist(filepath.Join(dir, "internal", "cli"), dir, idx)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 violations with allowlist entry, got %d: %+v", len(got), got)
	}
}

// TestWalker_ForceToAllowlist_InlineMarkerHonoredOutsideSet pins that the new
// tier is scoped: a generic host package outside the force-to-allowlist set
// (and outside the hard-fail set) still honors an inline plugin-import marker
// as before.
func TestWalker_ForceToAllowlist_InlineMarkerHonoredOutsideSet(t *testing.T) {
	dir := t.TempDir()
	capabilityDir := filepath.Join(dir, "internal", "capability")
	if err := os.MkdirAll(capabilityDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	src := `package capability

// purity-allow:plugin-import:legacy-embedded-registration
import _ "wefthq.dev/weft/plugins/weft-local/workflows"
`
	if err := os.WriteFile(filepath.Join(capabilityDir, "fixture.go"), []byte(src), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	got, err := lintWithAllowlist(filepath.Join(dir, "internal", "capability"), dir, newAllowlistIndex())
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 violations with inline marker outside force-to-allowlist dirs, got %d: %+v", len(got), got)
	}
}
