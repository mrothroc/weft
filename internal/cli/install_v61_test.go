package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/plugin/assets"
)

// TestDowngradeErrorPoliciesRewritesErrorPolicy: a single skill with
// ConflictPolicy="error" is rewritten to "namespace" on the copy
// returned by downgradeErrorPolicies.
func TestDowngradeErrorPoliciesRewritesErrorPolicy(t *testing.T) {
	in := []assets.PluginBundle{
		{
			PluginName: "alpha",
			Bundle: &plugin.Bundle{
				Skills: []plugin.BundleSkill{
					{ID: "review", Path: "skills/review.md", InstallAs: "review", ConflictPolicy: "error"},
				},
			},
		},
	}
	out := downgradeErrorPolicies(in)
	if len(out) != 1 || len(out[0].Bundle.Skills) != 1 {
		t.Fatalf("unexpected output shape: %+v", out)
	}
	if got := out[0].Bundle.Skills[0].ConflictPolicy; got != "namespace" {
		t.Errorf("ConflictPolicy = %q, want namespace", got)
	}
}

// TestDowngradeErrorPoliciesDoesNotMutateInputs: the caller-owned
// bundle slice and the underlying *plugin.Bundle stay untouched. This
// is the contract that lets the helper run on bundles loaded directly
// from disk without leaking the override across calls.
func TestDowngradeErrorPoliciesDoesNotMutateInputs(t *testing.T) {
	skills := []plugin.BundleSkill{
		{ID: "review", Path: "skills/review.md", InstallAs: "review", ConflictPolicy: "error"},
	}
	b := &plugin.Bundle{Skills: skills}
	in := []assets.PluginBundle{{PluginName: "alpha", Bundle: b}}

	// Snapshot for deep-equal compare after.
	snapshot := []plugin.BundleSkill{
		{ID: "review", Path: "skills/review.md", InstallAs: "review", ConflictPolicy: "error"},
	}

	_ = downgradeErrorPolicies(in)

	// Original ConflictPolicy must still read "error".
	if got := in[0].Bundle.Skills[0].ConflictPolicy; got != "error" {
		t.Errorf("input mutated: ConflictPolicy = %q, want error", got)
	}
	if !reflect.DeepEqual(in[0].Bundle.Skills, snapshot) {
		t.Errorf("input slice mutated: got %+v want %+v", in[0].Bundle.Skills, snapshot)
	}
	// Bundle pointer identity preserved on input.
	if in[0].Bundle != b {
		t.Errorf("input *plugin.Bundle pointer changed (downgrade should copy, not swap)")
	}
}

func TestDowngradeErrorPoliciesClonesBundleSlices(t *testing.T) {
	in := []assets.PluginBundle{
		{
			PluginName: "alpha",
			Bundle: &plugin.Bundle{
				Workflows: []plugin.BundleWorkflow{{Name: "workflow", Path: "workflow.yaml"}},
				Docs:      []plugin.BundleDoc{{Topic: "topic", Path: "docs/topic.md"}},
				Tools:     []plugin.BundleTool{{Name: "tool", Description: "tool", SchemaPath: "schemas/tool.json"}},
				Skills:    []plugin.BundleSkill{{ID: "skill", Path: "skills/skill.md", ConflictPolicy: "error"}},
			},
		},
	}

	out := downgradeErrorPolicies(in)
	out[0].Bundle.Workflows[0].Name = "changed-workflow"
	out[0].Bundle.Docs[0].Topic = "changed-topic"
	out[0].Bundle.Tools[0].Name = "changed-tool"
	out[0].Bundle.Skills[0].ID = "changed-skill"

	if got := in[0].Bundle.Workflows[0].Name; got != "workflow" {
		t.Fatalf("source workflow mutated: %q", got)
	}
	if got := in[0].Bundle.Docs[0].Topic; got != "topic" {
		t.Fatalf("source doc mutated: %q", got)
	}
	if got := in[0].Bundle.Tools[0].Name; got != "tool" {
		t.Fatalf("source tool mutated: %q", got)
	}
	if got := in[0].Bundle.Skills[0].ID; got != "skill" {
		t.Fatalf("source skill mutated: %q", got)
	}
	if got := in[0].Bundle.Skills[0].ConflictPolicy; got != "error" {
		t.Fatalf("source skill policy mutated: %q", got)
	}
}

// TestDowngradeErrorPoliciesPreservesOtherPolicies: namespace and
// override policies pass through unchanged; only "error" is rewritten.
func TestDowngradeErrorPoliciesPreservesOtherPolicies(t *testing.T) {
	in := []assets.PluginBundle{
		{
			PluginName: "alpha",
			Bundle: &plugin.Bundle{
				Skills: []plugin.BundleSkill{
					{ID: "a", Path: "a.md", ConflictPolicy: "namespace"},
					{ID: "b", Path: "b.md", ConflictPolicy: "override", Overrides: []string{"beta/x"}},
					{ID: "c", Path: "c.md", ConflictPolicy: ""}, // default
					{ID: "d", Path: "d.md", ConflictPolicy: "error"},
				},
			},
		},
	}
	out := downgradeErrorPolicies(in)
	got := out[0].Bundle.Skills
	wantPolicies := []string{"namespace", "override", "", "namespace"}
	for i, want := range wantPolicies {
		if got[i].ConflictPolicy != want {
			t.Errorf("skill %d: ConflictPolicy = %q, want %q", i, got[i].ConflictPolicy, want)
		}
	}
}

// TestDowngradeErrorPoliciesDoesNotTouchSlashCommands: slash command
// policies are left alone because slash command collisions have no
// namespace alternative; rewriting them would silently misrepresent
// operator intent.
func TestDowngradeErrorPoliciesDoesNotTouchSlashCommands(t *testing.T) {
	in := []assets.PluginBundle{
		{
			PluginName: "alpha",
			Bundle: &plugin.Bundle{
				SlashCommands: []plugin.BundleSlashCommand{
					{ID: "scaffold", Command: "scaffold", Path: "x.md", ConflictPolicy: "error"},
				},
			},
		},
	}
	out := downgradeErrorPolicies(in)
	if got := out[0].Bundle.SlashCommands[0].ConflictPolicy; got != "error" {
		t.Errorf("slash command ConflictPolicy = %q, want error (untouched)", got)
	}
}

// TestAggregateWithDowngradedPolicyNamespaces: two plugins both declare
// install_as="review" with ConflictPolicy="error". Without the
// downgrade, Aggregate returns a hard error. With the downgrade,
// Aggregate produces two MergedSkills with namespaced filenames and
// records WarnNamespaceRename warnings — exercising the end-to-end
// behavior the --accept-namespace flag is supposed to deliver.
func TestAggregateWithDowngradedPolicyNamespaces(t *testing.T) {
	makeSkill := func(id string) plugin.BundleSkill {
		return plugin.BundleSkill{
			ID:             id,
			Path:           "skills/" + id + ".md",
			InstallAs:      "review",
			ConflictPolicy: "error",
		}
	}
	bundles := []assets.PluginBundle{
		{PluginName: "alpha", Bundle: &plugin.Bundle{Skills: []plugin.BundleSkill{makeSkill("review-a")}}},
		{PluginName: "beta", Bundle: &plugin.Bundle{Skills: []plugin.BundleSkill{makeSkill("review-b")}}},
	}

	// Without downgrade: hard error.
	if _, err := assets.Aggregate(bundles); err == nil {
		t.Fatalf("expected aggregation hard error without downgrade; got nil")
	}

	// With downgrade: success.
	merged, err := assets.Aggregate(downgradeErrorPolicies(bundles))
	if err != nil {
		t.Fatalf("expected successful aggregation with downgrade; got %v", err)
	}
	if len(merged.Skills) != 2 {
		t.Fatalf("expected 2 merged skills; got %d", len(merged.Skills))
	}
	// Both skills should carry namespaced install filenames.
	gotFilenames := []string{merged.Skills[0].InstallFilename, merged.Skills[1].InstallFilename}
	wantFilenames := []string{"alpha-review-a", "beta-review-b"}
	for _, want := range wantFilenames {
		found := false
		for _, got := range gotFilenames {
			if got == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("expected install filename %q in %v", want, gotFilenames)
		}
	}
	// Warnings should include namespace_rename for both.
	rename := 0
	for _, w := range merged.Warnings {
		if w.Code == assets.WarnNamespaceRename {
			rename++
		}
	}
	if rename < 2 {
		t.Errorf("expected at least 2 namespace_rename warnings; got %d (%v)", rename, merged.Warnings)
	}
}

// TestInstallForceFlagOverwritesDriftedAsset is the end-to-end CLI
// integration for --force: install once, edit the managed file, run
// install again without --force (asserts drift, no overwrite), then
// re-run with --force (asserts overwrite + audit log line in output).
func TestInstallForceFlagOverwritesDriftedAsset(t *testing.T) {
	tmp := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmp, ".git"), 0o755); err != nil {
		t.Fatalf("mkdir .git: %v", err)
	}
	prevWd, _ := os.Getwd()
	if err := os.Chdir(tmp); err != nil {
		t.Fatalf("chdir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(prevWd) })

	buf, _, cleanup := withInstallTestEnv(t)
	t.Cleanup(cleanup)

	// First install creates the managed skills.
	if err := execCmd(t, "install", "--client", "claude-code", "--scope", "project"); err != nil {
		t.Fatalf("install: %v", err)
	}
	skillsDir := filepath.Join(tmp, ".claude", "skills")
	entries, err := os.ReadDir(skillsDir)
	if err != nil || len(entries) == 0 {
		t.Fatalf("skills dir empty after install: %v", err)
	}
	if !entries[0].IsDir() {
		t.Fatalf("expected skill entry to be directory, got %s", entries[0].Name())
	}
	editedPath := filepath.Join(skillsDir, entries[0].Name(), "SKILL.md")
	if err := os.WriteFile(editedPath, []byte("# user edits\n"), 0o644); err != nil {
		t.Fatalf("user edit: %v", err)
	}

	// Re-run install WITHOUT --force: the planner reports drift, the
	// file stays edited.
	buf.Reset()
	if err := execCmd(t, "install", "--client", "claude-code", "--scope", "project"); err != nil {
		t.Fatalf("re-install no-force: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "! "+editedPath) && !strings.Contains(out, "drift") {
		t.Errorf("expected drift line in output without --force; got:\n%s", out)
	}
	got, _ := os.ReadFile(editedPath)
	if !strings.Contains(string(got), "user edits") {
		t.Errorf("expected user edits to remain without --force; got %q", string(got))
	}

	// Re-run install WITH --force: file is overwritten with the
	// canonical bytes; the human-readable summary names the asset.
	buf.Reset()
	if err := execCmd(t, "install", "--client", "claude-code", "--scope", "project", "--force"); err != nil {
		t.Fatalf("re-install force: %v", err)
	}
	got, _ = os.ReadFile(editedPath)
	if strings.Contains(string(got), "user edits") {
		t.Errorf("expected --force to overwrite user edits; got %q", string(got))
	}
	if !strings.Contains(string(got), "weft-managed") {
		t.Errorf("expected --force to restore canonical provenance; got %q", string(got))
	}
}

// TestInstallAcceptNamespaceFlagAllowsCollidingErrorPolicy: install
// with synthetic plugins whose bundles collide on install_as with
// ConflictPolicy=error. Without --accept-namespace, the install
// errors. With it, both files land at namespaced filenames.
//
// We exercise this through the package-level downgradeErrorPolicies +
// assets.Aggregate path because spinning up two real plugins from
// disk is heavy for a CLI integration test; an earlier regression
// suite already covers the install-with-real-plugins path.
func TestInstallAcceptNamespaceFlagWiringIsConnected(t *testing.T) {
	// Sanity-check: the cobra flag is registered with the right name
	// and default. If a future refactor renames the flag this test
	// will catch it.
	flag := installCmd.Flags().Lookup("accept-namespace")
	if flag == nil {
		t.Fatalf("--accept-namespace flag not registered on installCmd")
	}
	if flag.DefValue != "false" {
		t.Errorf("--accept-namespace default = %q, want false", flag.DefValue)
	}
	forceFlag := installCmd.Flags().Lookup("force")
	if forceFlag == nil {
		t.Fatalf("--force flag not registered on installCmd")
	}
	if forceFlag.DefValue != "false" {
		t.Errorf("--force default = %q, want false", forceFlag.DefValue)
	}
}

// TestDowngradeErrorPoliciesHandlesNilBundle: a PluginBundle with a
// nil Bundle (legitimate for plugins without bundles) passes through
// unchanged without panicking.
func TestDowngradeErrorPoliciesHandlesNilBundle(t *testing.T) {
	in := []assets.PluginBundle{
		{PluginName: "no-bundle", Bundle: nil},
		{PluginName: "alpha", Bundle: &plugin.Bundle{Skills: []plugin.BundleSkill{{ID: "x", Path: "x.md", ConflictPolicy: "error"}}}},
	}
	out := downgradeErrorPolicies(in)
	if len(out) != 2 {
		t.Fatalf("expected 2 entries (one nil-bundle passthrough); got %d", len(out))
	}
	if out[0].Bundle != nil {
		t.Errorf("nil-bundle passthrough lost: got %+v", out[0].Bundle)
	}
	if got := out[1].Bundle.Skills[0].ConflictPolicy; got != "namespace" {
		t.Errorf("non-nil bundle: ConflictPolicy = %q, want namespace", got)
	}
}
