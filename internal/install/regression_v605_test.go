package install

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/plugin/assets"
)

// Regression coverage for the install pipeline.
//
// This file packages the six release-locking scenarios for the install
// pipeline. Each scenario is implemented as one Test function so
// CI failure messages map 1:1 to the scenario that regressed.
//
// The tests use the `assets.Aggregate` aggregator and a per-adapter
// `PlanAssets+ApplyAssets` round-trip — the same path the CLI uses (see
// internal/cli/install_assets.go) — to keep the surface realistic without
// spinning a full PluginManager. Synthetic in-memory `assets.PluginBundle`
// slices stand in for the discovery output so we can exercise edge cases
// (5-way namespace conflict, slash collision) that the real bundled plugins
// don't produce.

// regSkill assembles a minimal manifest skill with sensible defaults for
// these regression tests. Tests opt into install_as / conflict_policy by
// setting them on the returned value.
func regSkill(id, path string) plugin.BundleSkill {
	return plugin.BundleSkill{
		ID:          id,
		Name:        id,
		Path:        path,
		Title:       id,
		Description: "Regression skill " + id,
	}
}

// regSlashCmd assembles a minimal manifest slash command.
func regSlashCmd(id, command, path string) plugin.BundleSlashCommand {
	return plugin.BundleSlashCommand{
		ID:          id,
		Command:     command,
		Path:        path,
		Title:       id,
		Description: "Regression slash command " + id,
	}
}

// regPB wraps a single skill+slash bundle into a PluginBundle. Either
// slice may be nil.
func regPB(name string, skills []plugin.BundleSkill, cmds []plugin.BundleSlashCommand) assets.PluginBundle {
	return assets.PluginBundle{
		PluginName: name,
		Bundle:     &plugin.Bundle{Skills: skills, SlashCommands: cmds},
	}
}

// regReader builds a fakeReader stand-in keyed by (plugin, path) tuples.
// Each entry's Content is what `readSourceFile` returns. Tests only care
// about the rendered file body — provenance is appended by the renderer
// regardless of input frontmatter.
func regReader(entries ...struct{ Plugin, Path, Content string }) func(string, string) ([]byte, error) {
	files := map[string]string{}
	for _, e := range entries {
		files[e.Plugin+"|"+e.Path] = e.Content
	}
	return func(p, path string) ([]byte, error) {
		v, ok := files[p+"|"+path]
		if !ok {
			return nil, os.ErrNotExist
		}
		return []byte(v), nil
	}
}

// listFilesUnder walks `root` and returns relative paths sorted. Used to
// assert that no partial state hits disk after a plan-time error.
func listFilesUnder(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		out = append(out, rel)
		return nil
	})
	sort.Strings(out)
	return out
}

// TestV605_Phase6_E2E_LocalAndPlatformSkillsLandWithProvenance is the
// first regression scenario: spin up a temp config dir, install with
// weft-local + weft-platform, verify both sets of skills land at expected
// paths with expected provenance.
//
// We model weft-local as contributing one SDLC-side skill ("se-protocol")
// and weft-platform as contributing two representative skills
// (custom-workflow, gate-authoring). The exact weft-local skill set in
// production is irrelevant here — what we're locking in is the pipeline
// routing both plugins' skills into
// <root>/.claude/skills/<id>/SKILL.md
// with the canonical provenance comment.
func TestV605_Phase6_E2E_LocalAndPlatformSkillsLandWithProvenance(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	bundles := []assets.PluginBundle{
		regPB("weft-local",
			[]plugin.BundleSkill{regSkill("se-protocol", "skills/se-protocol.md")},
			nil,
		),
		regPB("weft-platform",
			[]plugin.BundleSkill{
				regSkill("custom-workflow", "skills/custom-workflow.md"),
				regSkill("gate-authoring", "skills/gate-authoring.md"),
			},
			nil,
		),
	}
	merged, err := assets.Aggregate(bundles)
	if err != nil {
		t.Fatalf("Aggregate: %v", err)
	}
	if got, want := len(merged.Skills), 3; got != want {
		t.Fatalf("merged skills = %d, want %d (%+v)", got, want, merged.Skills)
	}

	reader := regReader(
		struct{ Plugin, Path, Content string }{Plugin: "weft-local", Path: "skills/se-protocol.md",
			Content: "---\nname: se-protocol\ndescription: SDLC protocol\n---\n# SDLC body\n"},
		struct{ Plugin, Path, Content string }{Plugin: "weft-platform", Path: "skills/custom-workflow.md",
			Content: "---\nname: custom-workflow\ndescription: workflow authoring\n---\n# Custom workflow body\n"},
		struct{ Plugin, Path, Content string }{Plugin: "weft-platform", Path: "skills/gate-authoring.md",
			Content: "---\nname: gate-authoring\ndescription: gate authoring\n---\n# Gate authoring body\n"},
	)

	ins := &claudeCodeInstaller{}
	plan, err := ins.PlanAssets(AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "v6.0.5",
		Merged:      merged,
	}, reader)
	if err != nil {
		t.Fatalf("PlanAssets: %v", err)
	}
	if len(plan.Writes) != 3 {
		t.Fatalf("plan writes = %d, want 3 (%+v)", len(plan.Writes), plan.Writes)
	}
	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatalf("ApplyAssets: %v", err)
	}

	// Each expected file is at <home>/.claude/skills/<id>/SKILL.md and
	// carries the provenance comment naming its source plugin/asset.
	expect := []struct {
		path     string
		source   string
		stem     string
		bodyPart string
	}{
		{claudeSkillFile(home, "custom-workflow"), "weft-platform/custom-workflow", "custom-workflow", "# Custom workflow body"},
		{claudeSkillFile(home, "gate-authoring"), "weft-platform/gate-authoring", "gate-authoring", "# Gate authoring body"},
		{claudeSkillFile(home, "se-protocol"), "weft-local/se-protocol", "se-protocol", "# SDLC body"},
	}
	for _, e := range expect {
		data, err := os.ReadFile(e.path)
		if err != nil {
			t.Errorf("missing %s: %v", e.path, err)
			continue
		}
		got := string(data)
		wantHeader := "<!-- weft-managed: source=" + e.source + " stem=" + e.stem + " hash=sha256:"
		if !strings.Contains(got, wantHeader) {
			t.Errorf("file %s missing provenance header %q; got:\n%s", e.path, wantHeader, got)
		}
		if !strings.Contains(got, e.bodyPart) {
			t.Errorf("file %s missing body fragment %q; got:\n%s", e.path, e.bodyPart, got)
		}
	}

	// Index records all three managed entries.
	idx, err := readManagedIndex(filepath.Join(home, ".claude", ".weft-managed-index.json"))
	if err != nil {
		t.Fatalf("readManagedIndex: %v", err)
	}
	if len(idx.Entries) != 3 {
		t.Errorf("index entries = %d, want 3 (%+v)", len(idx.Entries), idx.Entries)
	}
	gotSources := map[string]bool{}
	for _, e := range idx.Entries {
		gotSources[e.SourcePlugin+"/"+e.SourceID] = true
	}
	for _, want := range []string{"weft-local/se-protocol", "weft-platform/custom-workflow", "weft-platform/gate-authoring"} {
		if !gotSources[want] {
			t.Errorf("index missing entry for %s; got %v", want, gotSources)
		}
	}
}

// TestV605_Phase6_WeftLocalDisabled_NoSDLCAssetsLeak is the second
// regression scenario: when weft-local is disabled, no SDLC
// tools/workflows/skills/docs leak through any code path.
//
// The asset-pipeline arm of that requirement (skills + slash commands)
// is exercised here; the in-process MCP-tool / docs / workflow filtering
// is covered by internal/app/app_plugins_disabled_test.go.
// Together those two tests prove the cascade reaches all the way to
// disk: no managed files, no managed index.
func TestV605_Phase6_WeftLocalDisabled_NoSDLCAssetsLeak(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	allBundles := []assets.PluginBundle{
		regPB("weft-local",
			[]plugin.BundleSkill{regSkill("se-protocol", "skills/se-protocol.md")},
			[]plugin.BundleSlashCommand{regSlashCmd("plan", "plan", "commands/plan.md")},
		),
		regPB("weft-platform",
			[]plugin.BundleSkill{regSkill("custom-workflow", "skills/custom-workflow.md")},
			nil,
		),
	}

	// Mirror what loadActivePluginBundles does: drop disabled plugins
	// before they reach Aggregate. This is the exact filter the CLI's
	// install pipeline applies.
	disabled := map[string]struct{}{"weft-local": {}}
	var filtered []assets.PluginBundle
	for _, b := range allBundles {
		if _, skip := disabled[b.PluginName]; skip {
			continue
		}
		filtered = append(filtered, b)
	}

	merged, err := assets.Aggregate(filtered)
	if err != nil {
		t.Fatalf("Aggregate: %v", err)
	}
	for _, s := range merged.Skills {
		if s.SourcePlugin == "weft-local" {
			t.Errorf("weft-local skill leaked into merged set: %+v", s)
		}
	}
	for _, c := range merged.SlashCommands {
		if c.SourcePlugin == "weft-local" {
			t.Errorf("weft-local slash command leaked into merged set: %+v", c)
		}
	}

	reader := regReader(
		struct{ Plugin, Path, Content string }{Plugin: "weft-platform", Path: "skills/custom-workflow.md",
			Content: "# custom workflow\n"},
	)
	ins := &claudeCodeInstaller{}
	plan, err := ins.PlanAssets(AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "v6.0.5",
		Merged:      merged,
	}, reader)
	if err != nil {
		t.Fatalf("PlanAssets: %v", err)
	}
	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatalf("ApplyAssets: %v", err)
	}

	// Walk the install root: the only thing weft should have written is
	// the weft-platform skill + the index. No SDLC artifact is allowed.
	got := listFilesUnder(t, filepath.Join(home, ".claude"))
	want := []string{
		".weft-managed-index.json",
		filepath.Join("skills", "custom-workflow", "SKILL.md"),
	}
	if !equalSorted(got, want) {
		t.Errorf("disk contents = %v, want %v", got, want)
	}
	for _, f := range got {
		if strings.Contains(f, "se-protocol") || strings.Contains(f, "plan") && strings.HasPrefix(f, "commands") {
			t.Errorf("SDLC asset leaked to disk: %s", f)
		}
	}
}

// TestV605_Phase6_FivePluginNamespaceConflict locks in the namespace
// conflict policy at non-trivial fan-out: 5 plugins all request the
// same install_as filename, all declare conflict_policy=namespace.
// Aggregate must produce 5 distinct namespaced files, and PlanAssets +
// ApplyAssets must write all 5 to disk with the renamed-stem provenance.
//
// This is the third regression scenario.
func TestV605_Phase6_FivePluginNamespaceConflict(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	pluginNames := []string{"alpha", "beta", "gamma", "delta", "epsilon"}
	bundles := make([]assets.PluginBundle, 0, len(pluginNames))
	readerEntries := make([]struct{ Plugin, Path, Content string }, 0, len(pluginNames))
	for _, n := range pluginNames {
		s := regSkill("review", "skills/review.md")
		s.InstallAs = "review"
		s.ConflictPolicy = "namespace"
		bundles = append(bundles, regPB(n, []plugin.BundleSkill{s}, nil))
		readerEntries = append(readerEntries, struct{ Plugin, Path, Content string }{
			Plugin: n, Path: "skills/review.md",
			Content: "# review body from " + n + "\n",
		})
	}

	merged, err := assets.Aggregate(bundles)
	if err != nil {
		t.Fatalf("Aggregate: %v", err)
	}
	if len(merged.Skills) != len(pluginNames) {
		t.Fatalf("merged skills = %d, want %d (%+v)", len(merged.Skills), len(pluginNames), merged.Skills)
	}
	// Every install filename must be the namespaced form "<plugin>-review".
	wantInstalls := map[string]string{}
	for _, n := range pluginNames {
		wantInstalls[n+"-review"] = n
	}
	for _, s := range merged.Skills {
		who, ok := wantInstalls[s.InstallFilename]
		if !ok {
			t.Errorf("unexpected install filename %q (%+v)", s.InstallFilename, s)
			continue
		}
		if s.SourcePlugin != who {
			t.Errorf("install %q sourced from %s, want %s", s.InstallFilename, s.SourcePlugin, who)
		}
		if s.RequestedInstallStem != "review" {
			t.Errorf("install %q RequestedInstallStem = %q, want %q", s.InstallFilename, s.RequestedInstallStem, "review")
		}
	}
	// One namespace_rename warning per skill (5 inputs, 5 renames — the
	// first collision renames both the existing and incoming sides, so
	// every later arrival adds one more rename).
	renameCount := 0
	for _, w := range merged.Warnings {
		if w.Code == assets.WarnNamespaceRename {
			renameCount++
		}
	}
	if renameCount != len(pluginNames) {
		t.Errorf("namespace_rename warning count = %d, want %d (warnings = %+v)", renameCount, len(pluginNames), merged.Warnings)
	}

	reader := regReader(readerEntries...)
	ins := &claudeCodeInstaller{}
	plan, err := ins.PlanAssets(AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "v6.0.5",
		Merged:      merged,
	}, reader)
	if err != nil {
		t.Fatalf("PlanAssets: %v", err)
	}
	if len(plan.Writes) != len(pluginNames) {
		t.Fatalf("plan writes = %d, want %d (%+v)", len(plan.Writes), len(pluginNames), plan.Writes)
	}
	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatalf("ApplyAssets: %v", err)
	}

	// All 5 namespaced files exist, each carrying the rename in its
	// provenance ("stem=review→<plugin>-review").
	for _, n := range pluginNames {
		path := claudeSkillFile(home, n+"-review")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("missing %s: %v", path, err)
			continue
		}
		header := "<!-- weft-managed: source=" + n + "/review stem=review→" + n + "-review hash=sha256:"
		if !strings.Contains(string(data), header) {
			t.Errorf("file %s missing rename-aware provenance %q; got:\n%s", path, header, data)
		}
		if !strings.Contains(string(data), "review body from "+n) {
			t.Errorf("file %s missing per-plugin body marker; got:\n%s", path, data)
		}
	}
}

// TestV605_Phase6_TwoPluginSlashCommandConflict_FailsWithNamedSource
// locks in the slash-command keyspace contract: two plugins claiming
// the same /<command> must hard-error at Aggregate time, naming both
// sources, with no partial state on disk.
//
// This is the inverse of the namespace skill case — slash commands have
// no namespace/override semantics by design (see aggregateSlashCommands).
func TestV605_Phase6_TwoPluginSlashCommandConflict_FailsWithNamedSource(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	bundles := []assets.PluginBundle{
		regPB("alpha", nil, []plugin.BundleSlashCommand{
			regSlashCmd("review", "review", "commands/review.md"),
		}),
		regPB("beta", nil, []plugin.BundleSlashCommand{
			regSlashCmd("review", "review", "commands/review.md"),
		}),
	}

	_, err := assets.Aggregate(bundles)
	if err == nil {
		t.Fatalf("expected hard error from slash-command collision; got nil")
	}
	msg := err.Error()
	for _, want := range []string{`"/review"`, "alpha/review", "beta/review"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error message %q missing substring %q", msg, want)
		}
	}

	// No file should have been written in any client root — Aggregate
	// failed before the per-adapter pipeline ever ran, so the install
	// root must be untouched. We exercise the ApplyAssets contract here:
	// a caller that ignores the error and tries to apply a nil plan must
	// not be how partial state lands. So: never invoke ApplyAssets on a
	// failed Aggregate, and confirm the install root is empty.
	root := filepath.Join(home, ".claude")
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		got := listFilesUnder(t, root)
		if len(got) > 0 {
			t.Errorf("install root not empty after failed Aggregate: %v", got)
		}
	}
}

// TestV605_Phase6_IdempotencyNoChanges locks in idempotency: Plan +
// Apply twice in a row with identical inputs must produce a no-op second
// pass — empty Writes / Removals / Drift, and zero file mutations on disk.
func TestV605_Phase6_IdempotencyNoChanges(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	bundles := []assets.PluginBundle{
		regPB("weft-platform",
			[]plugin.BundleSkill{regSkill("custom-workflow", "skills/custom-workflow.md")},
			nil,
		),
	}
	merged, err := assets.Aggregate(bundles)
	if err != nil {
		t.Fatalf("Aggregate: %v", err)
	}
	reader := regReader(struct{ Plugin, Path, Content string }{
		Plugin: "weft-platform", Path: "skills/custom-workflow.md",
		Content: "# custom workflow\n",
	})
	ins := &claudeCodeInstaller{}
	ctx := AssetContext{Scope: ScopeUser, WeftVersion: "v6.0.5", Merged: merged}

	plan1, err := ins.PlanAssets(ctx, reader)
	if err != nil {
		t.Fatalf("PlanAssets#1: %v", err)
	}
	if len(plan1.Writes) != 1 {
		t.Fatalf("plan1 writes = %d, want 1", len(plan1.Writes))
	}
	if err := ins.ApplyAssets(plan1); err != nil {
		t.Fatalf("ApplyAssets#1: %v", err)
	}

	// Capture (path, mtime, hash) for every file inside .claude after
	// the first apply. The second apply must not touch any of them.
	type stamp struct {
		size int64
		hash string
	}
	before := map[string]stamp{}
	root := filepath.Join(home, ".claude")
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		data, _ := os.ReadFile(path)
		info, _ := d.Info()
		before[path] = stamp{size: info.Size(), hash: hashContent(data)}
		return nil
	})
	if len(before) == 0 {
		t.Fatalf("expected at least the index + one skill file after first apply")
	}

	plan2, err := ins.PlanAssets(ctx, reader)
	if err != nil {
		t.Fatalf("PlanAssets#2: %v", err)
	}
	if !plan2.IsEmpty() {
		t.Errorf("plan2.IsEmpty() = false, want true; writes=%d removals=%d drift=%d",
			len(plan2.Writes), len(plan2.Removals), len(plan2.Drift))
	}
	if err := ins.ApplyAssets(plan2); err != nil {
		t.Fatalf("ApplyAssets#2: %v", err)
	}

	// Compare on-disk state. Apply may have rewritten the index (we
	// always re-marshal it), but the bytes must be identical to before.
	after := map[string]stamp{}
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		data, _ := os.ReadFile(path)
		info, _ := d.Info()
		after[path] = stamp{size: info.Size(), hash: hashContent(data)}
		return nil
	})
	if len(after) != len(before) {
		t.Errorf("file count changed: before=%d after=%d", len(before), len(after))
	}
	for p, b := range before {
		a, ok := after[p]
		if !ok {
			t.Errorf("file %s vanished after second apply", p)
			continue
		}
		if a.hash != b.hash {
			t.Errorf("file %s content changed after second apply (before=%s after=%s)", p, b.hash, a.hash)
		}
		if a.size != b.size {
			t.Errorf("file %s size changed after second apply (before=%d after=%d)", p, b.size, a.size)
		}
	}
}

// TestV605_Phase6_ReRunnableInstall_RemovesAUpdatesIndex locks in the
// "install A+B, then re-install with B only" delta: A's managed file
// is removed, B's is preserved untouched, and the index drops A's
// entry while keeping B's.
//
// This is the canonical uninstall-via-re-install flow; the explicit
// PlanUninstall path is covered separately. Both paths must agree on what
// "managed" means: only files with an index entry are touched.
func TestV605_Phase6_ReRunnableInstall_RemovesAUpdatesIndex(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &claudeCodeInstaller{}

	reader := regReader(
		struct{ Plugin, Path, Content string }{Plugin: "alpha", Path: "skills/a.md", Content: "# A body\n"},
		struct{ Plugin, Path, Content string }{Plugin: "beta", Path: "skills/b.md", Content: "# B body\n"},
	)

	// First install: A + B.
	mergedAB, err := assets.Aggregate([]assets.PluginBundle{
		regPB("alpha", []plugin.BundleSkill{regSkill("a", "skills/a.md")}, nil),
		regPB("beta", []plugin.BundleSkill{regSkill("b", "skills/b.md")}, nil),
	})
	if err != nil {
		t.Fatalf("Aggregate AB: %v", err)
	}
	plan1, err := ins.PlanAssets(AssetContext{Scope: ScopeUser, WeftVersion: "v", Merged: mergedAB}, reader)
	if err != nil {
		t.Fatalf("plan1: %v", err)
	}
	if err := ins.ApplyAssets(plan1); err != nil {
		t.Fatalf("apply1: %v", err)
	}
	aPath := claudeSkillFile(home, "a")
	bPath := claudeSkillFile(home, "b")
	if _, err := os.Stat(aPath); err != nil {
		t.Fatalf("expected %s after first install: %v", aPath, err)
	}
	bBefore, err := os.ReadFile(bPath)
	if err != nil {
		t.Fatalf("expected %s after first install: %v", bPath, err)
	}

	// Second install: B only (A removed from active plugin set, e.g.
	// added to plugins_disabled or uninstalled).
	mergedB, err := assets.Aggregate([]assets.PluginBundle{
		regPB("beta", []plugin.BundleSkill{regSkill("b", "skills/b.md")}, nil),
	})
	if err != nil {
		t.Fatalf("Aggregate B: %v", err)
	}
	plan2, err := ins.PlanAssets(AssetContext{Scope: ScopeUser, WeftVersion: "v", Merged: mergedB}, reader)
	if err != nil {
		t.Fatalf("plan2: %v", err)
	}
	if len(plan2.Writes) != 0 {
		t.Errorf("plan2 writes = %d, want 0 (B is unchanged)", len(plan2.Writes))
	}
	if len(plan2.Removals) != 1 {
		t.Errorf("plan2 removals = %d, want 1 (A removed)", len(plan2.Removals))
	}
	if got := plan2.Removals[0].Entry.SourcePlugin; got != "alpha" {
		t.Errorf("removal source plugin = %q, want %q", got, "alpha")
	}
	if err := ins.ApplyAssets(plan2); err != nil {
		t.Fatalf("apply2: %v", err)
	}

	// A is gone, B is unchanged.
	if _, err := os.Stat(aPath); !os.IsNotExist(err) {
		t.Errorf("expected %s to be removed after second install (err=%v)", aPath, err)
	}
	bAfter, err := os.ReadFile(bPath)
	if err != nil {
		t.Errorf("expected %s preserved: %v", bPath, err)
	} else if string(bAfter) != string(bBefore) {
		t.Errorf("B file content drifted after re-install\nbefore:\n%s\nafter:\n%s", bBefore, bAfter)
	}

	// Index has only B's entry.
	idx, err := readManagedIndex(filepath.Join(home, ".claude", ".weft-managed-index.json"))
	if err != nil {
		t.Fatalf("readManagedIndex: %v", err)
	}
	if len(idx.Entries) != 1 {
		t.Fatalf("index entries = %d, want 1 (%+v)", len(idx.Entries), idx.Entries)
	}
	if got := idx.Entries[0].SourcePlugin + "/" + idx.Entries[0].SourceID; got != "beta/b" {
		t.Errorf("remaining index entry = %q, want %q", got, "beta/b")
	}

	// Defensive: index JSON must round-trip cleanly (no schema drift).
	raw, err := os.ReadFile(filepath.Join(home, ".claude", ".weft-managed-index.json"))
	if err != nil {
		t.Fatalf("read raw index: %v", err)
	}
	var roundtrip ManagedIndex
	if err := json.Unmarshal(raw, &roundtrip); err != nil {
		t.Errorf("index JSON does not parse cleanly: %v", err)
	}
}

// equalSorted compares two pre-sortable string slices for equality.
func equalSorted(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	aa := append([]string(nil), a...)
	bb := append([]string(nil), b...)
	sort.Strings(aa)
	sort.Strings(bb)
	for i := range aa {
		if aa[i] != bb[i] {
			return false
		}
	}
	return true
}
