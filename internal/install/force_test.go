package install

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"wefthq.dev/weft/internal/plugin/assets"
)

// memoryHandler buffers slog records for assertion. Tests install it as
// the default handler for the duration of the test, then read back the
// records produced during the test body.
type memoryHandler struct {
	mu      sync.Mutex
	records []slog.Record
}

func (h *memoryHandler) Enabled(_ context.Context, _ slog.Level) bool { return true }
func (h *memoryHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.records = append(h.records, r.Clone())
	return nil
}
func (h *memoryHandler) WithAttrs(_ []slog.Attr) slog.Handler { return h }
func (h *memoryHandler) WithGroup(_ string) slog.Handler      { return h }

// captureSlog installs a memoryHandler as the default slog logger and
// returns it plus a teardown that restores the original. Use t.Cleanup
// to invoke teardown.
func captureSlog(t *testing.T) *memoryHandler {
	t.Helper()
	h := &memoryHandler{}
	prev := slog.Default()
	slog.SetDefault(slog.New(h))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return h
}

// findRecord returns the first record whose message contains substr, or
// nil if no match exists. Used so tests don't depend on ordering between
// multiple force events.
func (h *memoryHandler) findRecord(substr string) *slog.Record {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.records {
		if strings.Contains(h.records[i].Message, substr) {
			return &h.records[i]
		}
	}
	return nil
}

// findAttr extracts the named attr value from a record. Returns the
// stringified value (or "") so callers can compare with ==.
func findAttr(r *slog.Record, key string) string {
	var got string
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == key {
			got = a.Value.String()
			return false
		}
		return true
	})
	return got
}

// TestForceOverwritesDriftedClaudeCodeSkill: a managed skill is edited
// by the user; without force the planner refuses; with force the
// planner overwrites and emits an INFO audit record.
func TestForceOverwritesDriftedClaudeCodeSkill(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &claudeCodeInstaller{}
	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "p", Path: "skills/a.md",
		Content: "---\nname: a\ndescription: original\n---\n# Body v2\n",
	})
	merged := makeMerged([]assets.MergedSkill{
		skill("p", "a", "a", "a", "original"),
	}, nil)

	// First install (clean slate).
	plan, err := ins.PlanAssets(AssetContext{
		Scope: ScopeUser, WeftVersion: "v", Merged: merged,
	}, reader)
	if err != nil {
		t.Fatalf("first plan: %v", err)
	}
	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatalf("first apply: %v", err)
	}

	// Operator edits the installed skill.
	skillPath := claudeSkillFile(home, "a")
	if err := os.WriteFile(skillPath, []byte("# user edits\n"), 0o644); err != nil {
		t.Fatalf("user edit: %v", err)
	}

	// Re-plan WITHOUT force: drift is detected, no Writes.
	plan, err = ins.PlanAssets(AssetContext{
		Scope: ScopeUser, WeftVersion: "v", Merged: merged, Force: false,
	}, reader)
	if err != nil {
		t.Fatalf("no-force plan: %v", err)
	}
	if len(plan.Drift) != 1 {
		t.Fatalf("no-force: drift = %d, want 1", len(plan.Drift))
	}
	if len(plan.Writes) != 0 {
		t.Fatalf("no-force: writes = %d, want 0", len(plan.Writes))
	}

	// Re-plan WITH force: drift graduates to a Write, slog INFO emitted.
	h := captureSlog(t)
	plan, err = ins.PlanAssets(AssetContext{
		Scope: ScopeUser, WeftVersion: "v", Merged: merged, Force: true,
	}, reader)
	if err != nil {
		t.Fatalf("force plan: %v", err)
	}
	if len(plan.Drift) != 0 {
		t.Fatalf("force: drift = %d, want 0 (drift should graduate to write)", len(plan.Drift))
	}
	if len(plan.Writes) != 1 {
		t.Fatalf("force: writes = %d, want 1", len(plan.Writes))
	}

	// Audit log: exactly one INFO record with prior_disk_hash + index_hash.
	rec := h.findRecord("force overwrite of managed asset")
	if rec == nil {
		t.Fatalf("expected slog INFO record about force overwrite; got none")
	}
	priorHash := findAttr(rec, "prior_disk_hash")
	if !strings.HasPrefix(priorHash, "sha256:") || priorHash == "sha256:" {
		t.Errorf("prior_disk_hash = %q, want non-empty sha256:...", priorHash)
	}
	indexHash := findAttr(rec, "index_hash")
	if !strings.HasPrefix(indexHash, "sha256:") || indexHash == priorHash {
		t.Errorf("index_hash = %q, want sha256:... distinct from prior_disk_hash", indexHash)
	}

	// Apply and verify the file is actually overwritten with the desired bytes.
	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatalf("force apply: %v", err)
	}
	got, err := os.ReadFile(skillPath)
	if err != nil {
		t.Fatalf("read skill after force: %v", err)
	}
	if !bytes.Contains(got, []byte("Body v2")) {
		t.Errorf("force apply did not overwrite file: %q", got)
	}
	if bytes.Contains(got, []byte("user edits")) {
		t.Errorf("force apply left user edits in place: %q", got)
	}
}

// TestForceOverwritesDriftedCodexBlock: codex AGENTS.md marker block is
// edited by the user; without force planner refuses; with force planner
// re-publishes the block.
func TestForceOverwritesDriftedCodexBlock(t *testing.T) {
	forceMarkerBlockMode(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &codexInstaller{}
	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "p", Path: "skills/a.md",
		Content: "---\nname: a\ndescription: aa\n---\n# Body of a\n",
	})
	merged := makeMerged([]assets.MergedSkill{
		skill("p", "a", "a", "a", "aa"),
	}, nil)

	// First install: writes the marker block.
	plan, err := ins.PlanAssets(AssetContext{
		Scope: ScopeUser, WeftVersion: "v", Merged: merged,
	}, reader)
	if err != nil {
		t.Fatalf("first plan: %v", err)
	}
	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatalf("first apply: %v", err)
	}

	// User edits the marker block contents in place.
	agentsPath := filepath.Join(home, ".codex", "AGENTS.md")
	got, err := os.ReadFile(agentsPath)
	if err != nil {
		t.Fatalf("read AGENTS.md: %v", err)
	}
	edited := bytes.Replace(got, []byte("Body of a"), []byte("MANGLED BY USER"), 1)
	if bytes.Equal(edited, got) {
		t.Fatalf("test setup: expected to find 'Body of a' substring")
	}
	if err := os.WriteFile(agentsPath, edited, 0o644); err != nil {
		t.Fatalf("user edit: %v", err)
	}

	// Re-plan with desired content unchanged. Without force: drift on
	// the unchanged-content fast path. With force: re-publish.
	plan, err = ins.PlanAssets(AssetContext{
		Scope: ScopeUser, WeftVersion: "v", Merged: merged, Force: false,
	}, reader)
	if err != nil {
		t.Fatalf("no-force plan: %v", err)
	}
	if len(plan.Drift) != 1 {
		t.Fatalf("no-force codex: drift = %d, want 1", len(plan.Drift))
	}
	if len(plan.Writes) != 0 {
		t.Fatalf("no-force codex: writes = %d, want 0", len(plan.Writes))
	}

	h := captureSlog(t)
	plan, err = ins.PlanAssets(AssetContext{
		Scope: ScopeUser, WeftVersion: "v", Merged: merged, Force: true,
	}, reader)
	if err != nil {
		t.Fatalf("force plan: %v", err)
	}
	if len(plan.Drift) != 0 {
		t.Fatalf("force codex: drift = %d, want 0", len(plan.Drift))
	}
	if len(plan.Writes) != 1 {
		t.Fatalf("force codex: writes = %d, want 1", len(plan.Writes))
	}
	rec := h.findRecord("force re-publish of codex managed block")
	if rec == nil {
		t.Fatalf("expected slog INFO record about force re-publish; got none")
	}
	if got := findAttr(rec, "path"); got != agentsPath {
		t.Errorf("path attr = %q, want %q", got, agentsPath)
	}
	if got := findAttr(rec, "asset_type"); got != string(AssetTypeAgentsMDBlock) {
		t.Errorf("asset_type attr = %q, want %q", got, AssetTypeAgentsMDBlock)
	}
	priorHash := findAttr(rec, "prior_disk_hash")
	if !strings.HasPrefix(priorHash, "sha256:") {
		t.Errorf("prior_disk_hash = %q, want sha256:...", priorHash)
	}

	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatalf("force apply: %v", err)
	}
	got, err = os.ReadFile(agentsPath)
	if err != nil {
		t.Fatalf("read AGENTS.md after force: %v", err)
	}
	s := string(got)
	if strings.Contains(s, "MANGLED BY USER") {
		t.Errorf("force apply did not strip user edits inside block: %q", s)
	}
	if !strings.Contains(s, "Body of a") {
		t.Errorf("force apply did not restore canonical body: %q", s)
	}
}

// TestForceDoesNotClobberUnmanagedFile: --force overrides drift on
// MANAGED entries only. An unmanaged file already at the destination
// path is still preserved (the operator must `rm` it explicitly).
func TestForceDoesNotClobberUnmanagedFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &claudeCodeInstaller{}
	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "p", Path: "skills/a.md",
		Content: "---\nname: a\ndescription: d\n---\n# Body\n",
	})
	merged := makeMerged([]assets.MergedSkill{
		skill("p", "a", "a", "a", "d"),
	}, nil)

	// User has a hand-authored skill at the destination path BEFORE
	// any weft install ever ran. There is no managed-index entry.
	skillPath := claudeSkillFile(home, "a")
	if err := os.MkdirAll(filepath.Dir(skillPath), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(skillPath, []byte("# user-authored\n"), 0o644); err != nil {
		t.Fatalf("user file: %v", err)
	}

	// Even with force=true, weft refuses to clobber an unmanaged file.
	// There's no recorded prior_disk_hash to audit against — the file
	// was never claimed by weft, so we have no story for what we'd
	// overwrite.
	plan, err := ins.PlanAssets(AssetContext{
		Scope: ScopeUser, WeftVersion: "v", Merged: merged, Force: true,
	}, reader)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(plan.Drift) != 1 {
		t.Fatalf("force on unmanaged: drift = %d, want 1", len(plan.Drift))
	}
	if len(plan.Writes) != 0 {
		t.Fatalf("force on unmanaged: writes = %d, want 0", len(plan.Writes))
	}
	if !strings.Contains(plan.Drift[0].Reason, "not managed by weft") {
		t.Errorf("expected unmanaged drift reason; got %q", plan.Drift[0].Reason)
	}
}

// TestForceIsIdempotent: after a force overwrite, re-running the
// planner without force produces no diff (drift cleared, hashes
// reconciled).
func TestForceIsIdempotent(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &claudeCodeInstaller{}
	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "p", Path: "skills/a.md",
		Content: "---\nname: a\ndescription: d\n---\n# Body\n",
	})
	merged := makeMerged([]assets.MergedSkill{
		skill("p", "a", "a", "a", "d"),
	}, nil)

	// Install + edit + force-overwrite + re-plan.
	plan, _ := ins.PlanAssets(AssetContext{Scope: ScopeUser, WeftVersion: "v", Merged: merged}, reader)
	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatalf("apply: %v", err)
	}
	skillPath := claudeSkillFile(home, "a")
	_ = os.WriteFile(skillPath, []byte("# edits\n"), 0o644)
	plan, _ = ins.PlanAssets(AssetContext{Scope: ScopeUser, WeftVersion: "v", Merged: merged, Force: true}, reader)
	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatalf("force apply: %v", err)
	}

	// Re-plan without force — should be idempotent.
	plan, err := ins.PlanAssets(AssetContext{Scope: ScopeUser, WeftVersion: "v", Merged: merged}, reader)
	if err != nil {
		t.Fatalf("idempotent plan: %v", err)
	}
	if !plan.IsEmpty() {
		t.Errorf("idempotent plan not empty: writes=%d removals=%d drift=%d",
			len(plan.Writes), len(plan.Removals), len(plan.Drift))
	}
}
