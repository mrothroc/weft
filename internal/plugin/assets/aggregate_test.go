package assets

import (
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/plugin"
)

// helpers ---------------------------------------------------------------

// skill builds a minimal BundleSkill for tests. Optional fields are set
// via successive helpers below.
func skill(id, path string) plugin.BundleSkill {
	return plugin.BundleSkill{ID: id, Name: id, Path: path}
}

func withInstallAs(s plugin.BundleSkill, installAs string) plugin.BundleSkill {
	s.InstallAs = installAs
	return s
}

func withPolicy(s plugin.BundleSkill, p string) plugin.BundleSkill {
	s.ConflictPolicy = p
	return s
}

func withOverrides(s plugin.BundleSkill, overrides ...string) plugin.BundleSkill {
	s.Overrides = overrides
	return s
}

func withPriority(s plugin.BundleSkill, p int) plugin.BundleSkill {
	s.Priority = &p
	return s
}

func withTargetClients(s plugin.BundleSkill, clients ...string) plugin.BundleSkill {
	s.TargetClients = clients
	return s
}

func slashCmd(id, command, path string) plugin.BundleSlashCommand {
	return plugin.BundleSlashCommand{ID: id, Command: command, Path: path}
}

func bundle(skills []plugin.BundleSkill, cmds []plugin.BundleSlashCommand) *plugin.Bundle {
	return &plugin.Bundle{Skills: skills, SlashCommands: cmds}
}

func pb(name string, b *plugin.Bundle) PluginBundle {
	return PluginBundle{PluginName: name, Bundle: b}
}

// findSkill returns the first MergedSkill matching the given InstallFilename.
func findSkill(t *testing.T, m *MergedAssets, install string) MergedSkill {
	t.Helper()
	for _, s := range m.Skills {
		if s.InstallFilename == install {
			return s
		}
	}
	t.Fatalf("no skill with InstallFilename %q in %+v", install, m.Skills)
	return MergedSkill{}
}

// AC tests --------------------------------------------------------------

// TestAggregate_Empty: no plugins -> empty MergedAssets, no error.
func TestAggregate_Empty(t *testing.T) {
	got, err := Aggregate(nil)
	if err != nil {
		t.Fatalf("Aggregate(nil) error = %v", err)
	}
	if got == nil {
		t.Fatal("Aggregate(nil) returned nil MergedAssets")
	}
	if len(got.Skills) != 0 || len(got.SlashCommands) != 0 || len(got.Warnings) != 0 {
		t.Errorf("expected empty MergedAssets, got %+v", got)
	}
}

// TestAggregate_NilBundle: a plugin with a nil Bundle contributes nothing
// and does not crash.
func TestAggregate_NilBundle(t *testing.T) {
	inputs := []PluginBundle{{PluginName: "ghost", Bundle: nil}}
	got, err := Aggregate(inputs)
	if err != nil {
		t.Fatalf("error = %v", err)
	}
	if len(got.Skills) != 0 {
		t.Errorf("expected no skills, got %v", got.Skills)
	}
}

// TestAggregate_SingleSkillNoInstallAs: install filename defaults to id.
func TestAggregate_SingleSkillNoInstallAs(t *testing.T) {
	inputs := []PluginBundle{
		pb("p1", bundle([]plugin.BundleSkill{skill("hello", "skills/hello.md")}, nil)),
	}
	got, err := Aggregate(inputs)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Skills) != 1 {
		t.Fatalf("got %d skills", len(got.Skills))
	}
	s := got.Skills[0]
	if s.InstallFilename != "hello" {
		t.Errorf("InstallFilename = %q, want %q", s.InstallFilename, "hello")
	}
	if s.RequestedInstallStem != "hello" {
		t.Errorf("RequestedInstallStem = %q, want %q", s.RequestedInstallStem, "hello")
	}
	if s.SourcePlugin != "p1" || s.SourceID != "hello" {
		t.Errorf("provenance = %s/%s, want p1/hello", s.SourcePlugin, s.SourceID)
	}
}

// TestAggregate_SingleSkillInstallAs: explicit install_as wins.
func TestAggregate_SingleSkillInstallAs(t *testing.T) {
	s := withInstallAs(skill("hello", "skills/hello.md"), "greeting")
	inputs := []PluginBundle{pb("p1", bundle([]plugin.BundleSkill{s}, nil))}
	got, err := Aggregate(inputs)
	if err != nil {
		t.Fatal(err)
	}
	if got.Skills[0].InstallFilename != "greeting" {
		t.Errorf("InstallFilename = %q, want greeting", got.Skills[0].InstallFilename)
	}
	if got.Skills[0].RequestedInstallStem != "greeting" {
		t.Errorf("RequestedInstallStem = %q", got.Skills[0].RequestedInstallStem)
	}
}

// TestAggregate_DistinctSkills: two plugins with distinct install_as.
func TestAggregate_DistinctSkills(t *testing.T) {
	a := skill("alpha", "a.md")
	b := skill("beta", "b.md")
	inputs := []PluginBundle{
		pb("p1", bundle([]plugin.BundleSkill{a}, nil)),
		pb("p2", bundle([]plugin.BundleSkill{b}, nil)),
	}
	got, err := Aggregate(inputs)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Skills) != 2 {
		t.Fatalf("got %d skills", len(got.Skills))
	}
	// Sorted by InstallFilename: alpha, beta
	if got.Skills[0].InstallFilename != "alpha" || got.Skills[1].InstallFilename != "beta" {
		t.Errorf("skills not sorted: %+v", got.Skills)
	}
}

// TestAggregate_NamespaceCollisionDefault: default policy for skills is
// namespace; both colliding skills are renamed to "<plugin>-<id>".
func TestAggregate_NamespaceCollisionDefault(t *testing.T) {
	a := withInstallAs(skill("review", "a.md"), "review")
	b := withInstallAs(skill("review", "b.md"), "review")
	inputs := []PluginBundle{
		pb("p1", bundle([]plugin.BundleSkill{a}, nil)),
		pb("p2", bundle([]plugin.BundleSkill{b}, nil)),
	}
	got, err := Aggregate(inputs)
	if err != nil {
		t.Fatalf("namespace policy should not error: %v", err)
	}
	if len(got.Skills) != 2 {
		t.Fatalf("got %d skills", len(got.Skills))
	}
	a2 := findSkill(t, got, "p1-review")
	b2 := findSkill(t, got, "p2-review")
	if a2.RequestedInstallStem != "review" || b2.RequestedInstallStem != "review" {
		t.Errorf("RequestedInstallStem should preserve original asks")
	}
	if len(got.Warnings) != 2 {
		t.Fatalf("expected 2 namespace_rename warnings, got %d: %+v", len(got.Warnings), got.Warnings)
	}
	for _, w := range got.Warnings {
		if w.Code != WarnNamespaceRename {
			t.Errorf("warning code = %q, want %q", w.Code, WarnNamespaceRename)
		}
	}
}

func TestAggregate_SDLCWorkflowStemCollisionNamespacesBothSkills(t *testing.T) {
	local := withInstallAs(skill("weft-sdlc-workflow", "skills/sdlc.md"), "weft-sdlc-workflow")
	cloud := withInstallAs(skill("weft-sdlc-workflow", "skills/sdlc.md"), "weft-sdlc-workflow")
	got, err := Aggregate([]PluginBundle{
		pb("weft-local", bundle([]plugin.BundleSkill{local}, nil)),
		pb("example-hosted-provider", bundle([]plugin.BundleSkill{cloud}, nil)),
	})
	if err != nil {
		t.Fatalf("Aggregate: %v", err)
	}

	// Skills are ordered by install filename.
	wantStems := []string{
		"example-hosted-provider-weft-sdlc-workflow",
		"weft-local-weft-sdlc-workflow",
	}
	if len(got.Skills) != len(wantStems) {
		t.Fatalf("skills = %d, want %d: %+v", len(got.Skills), len(wantStems), got.Skills)
	}
	for i, want := range wantStems {
		if got.Skills[i].InstallFilename != want {
			t.Errorf("skill[%d] install filename = %q, want %q", i, got.Skills[i].InstallFilename, want)
		}
		if got.Skills[i].InstallFilename == "weft-sdlc-workflow" {
			t.Errorf("skill[%d] retained contested plain stem", i)
		}
	}
	if len(got.Warnings) != 2 {
		t.Fatalf("warnings = %d, want 2: %+v", len(got.Warnings), got.Warnings)
	}
	for _, warning := range got.Warnings {
		if warning.Code != WarnNamespaceRename {
			t.Errorf("warning code = %q, want %q", warning.Code, WarnNamespaceRename)
		}
	}
}

func TestAggregate_RealDistinctSDLCStemsRemainVerbatim(t *testing.T) {
	inputs := []PluginBundle{
		pb("weft-local", bundle([]plugin.BundleSkill{
			withInstallAs(skill("weft-sdlc-workflow", "skills/sdlc.md"), "weft-sdlc-workflow"),
		}, nil)),
		pb("example-hosted-provider", bundle([]plugin.BundleSkill{
			withInstallAs(skill("example-hosted-storage", "skills/storage.md"), "example-hosted-storage"),
			withInstallAs(skill("weft-review-gates", "skills/review.md"), "weft-review-gates"),
		}, nil)),
	}
	got, err := Aggregate(inputs)
	if err != nil {
		t.Fatalf("Aggregate: %v", err)
	}
	if len(got.Warnings) != 0 {
		t.Fatalf("warnings = %+v, want none", got.Warnings)
	}
	want := []string{"example-hosted-storage", "weft-review-gates", "weft-sdlc-workflow"}
	if len(got.Skills) != len(want) {
		t.Fatalf("skills = %d, want %d: %+v", len(got.Skills), len(want), got.Skills)
	}
	for i := range want {
		if got.Skills[i].InstallFilename != want[i] {
			t.Errorf("skill[%d] install filename = %q, want %q", i, got.Skills[i].InstallFilename, want[i])
		}
	}
}

// TestAggregate_ErrorPolicyCollision: "error" policy on incoming skill
// with colliding install_as -> hard error naming both source plugins.
func TestAggregate_ErrorPolicyCollision(t *testing.T) {
	a := withInstallAs(skill("review", "a.md"), "review")
	b := withPolicy(withInstallAs(skill("review", "b.md"), "review"), "error")
	inputs := []PluginBundle{
		pb("p1", bundle([]plugin.BundleSkill{a}, nil)),
		pb("p2", bundle([]plugin.BundleSkill{b}, nil)),
	}
	_, err := Aggregate(inputs)
	if err == nil {
		t.Fatal("expected error policy collision")
	}
	for _, must := range []string{"p1/review", "p2/review", `"review"`, "incoming policy is error"} {
		if !strings.Contains(err.Error(), must) {
			t.Errorf("error = %q, missing %q", err.Error(), must)
		}
	}
}

// TestAggregate_OverridePolicyValid: incoming "override" with the
// existing ref listed in overrides[] -> existing dropped, incoming kept.
func TestAggregate_OverridePolicyValid(t *testing.T) {
	a := withInstallAs(skill("review", "a.md"), "review")
	b := withOverrides(
		withPolicy(withInstallAs(skill("review", "b.md"), "review"), "override"),
		"p1/review",
	)
	inputs := []PluginBundle{
		pb("p1", bundle([]plugin.BundleSkill{a}, nil)),
		pb("p2", bundle([]plugin.BundleSkill{b}, nil)),
	}
	got, err := Aggregate(inputs)
	if err != nil {
		t.Fatalf("valid override: %v", err)
	}
	if len(got.Skills) != 1 {
		t.Fatalf("got %d skills, want 1 (existing dropped)", len(got.Skills))
	}
	live := got.Skills[0]
	if live.SourcePlugin != "p2" || live.SourceID != "review" {
		t.Errorf("override winner = %s/%s, want p2/review", live.SourcePlugin, live.SourceID)
	}
	if !reflect.DeepEqual(live.OverridesApplied, []string{"p1/review"}) {
		t.Errorf("OverridesApplied = %v", live.OverridesApplied)
	}
}

// TestAggregate_OverridePolicyMissingTarget: incoming "override" that
// collides on install_as but doesn't list the existing ref -> hard error.
func TestAggregate_OverridePolicyMissingTarget(t *testing.T) {
	a := withInstallAs(skill("review", "a.md"), "review")
	b := withOverrides(
		withPolicy(withInstallAs(skill("review", "b.md"), "review"), "override"),
		"some-other-plugin/some-other-skill", // doesn't name p1/review
	)
	inputs := []PluginBundle{
		pb("p1", bundle([]plugin.BundleSkill{a}, nil)),
		pb("p2", bundle([]plugin.BundleSkill{b}, nil)),
	}
	_, err := Aggregate(inputs)
	if err == nil {
		t.Fatal("expected hard error for override missing target")
	}
	for _, must := range []string{"p2/review", "p1/review", "conflict_policy=override", `"review"`} {
		if !strings.Contains(err.Error(), must) {
			t.Errorf("error = %q, missing %q", err.Error(), must)
		}
	}
}

// TestAggregate_OverrideNoCollisionRecordsWarning: an override entry
// pointing at a live asset that doesn't collide on install_as is
// non-destructive; both are kept and a warning is recorded.
func TestAggregate_OverrideNoCollisionRecordsWarning(t *testing.T) {
	a := skill("alpha", "a.md") // install_as defaults to "alpha"
	b := withOverrides(skill("beta", "b.md"), "p1/alpha")
	inputs := []PluginBundle{
		pb("p1", bundle([]plugin.BundleSkill{a}, nil)),
		pb("p2", bundle([]plugin.BundleSkill{b}, nil)),
	}
	got, err := Aggregate(inputs)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Skills) != 2 {
		t.Errorf("got %d skills, want 2 (both kept)", len(got.Skills))
	}
	found := false
	for _, w := range got.Warnings {
		if w.Code == WarnOverrideUnappliedNoCollision && w.SourceRef == "p2/beta" && w.TargetRef == "p1/alpha" {
			found = true
		}
	}
	if !found {
		t.Errorf("expected override_unapplied_no_collision warning, got %+v", got.Warnings)
	}
}

// TestAggregate_OverrideTargetMissing: override entry references an
// asset not in the inputs at all -> warning recorded, asset kept.
func TestAggregate_OverrideTargetMissing(t *testing.T) {
	a := withOverrides(skill("alpha", "a.md"), "ghost/missing")
	inputs := []PluginBundle{pb("p1", bundle([]plugin.BundleSkill{a}, nil))}
	got, err := Aggregate(inputs)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Skills) != 1 {
		t.Fatalf("got %d skills", len(got.Skills))
	}
	if !reflect.DeepEqual(got.Skills[0].OverridesMissing, []string{"ghost/missing"}) {
		t.Errorf("OverridesMissing = %v", got.Skills[0].OverridesMissing)
	}
	found := false
	for _, w := range got.Warnings {
		if w.Code == WarnOverrideTargetMissing && w.TargetRef == "ghost/missing" {
			found = true
		}
	}
	if !found {
		t.Errorf("expected override_target_missing warning, got %+v", got.Warnings)
	}
}

// TestAggregate_OverrideAlreadyDropped: an override target that was
// previously dropped by an earlier override produces a different
// warning code than the simple "missing" case.
func TestAggregate_OverrideAlreadyDropped(t *testing.T) {
	// Load order: [p1: review (alpha), p2: review (overrides p1, alpha), p3: review-redundant overriding p1]
	a := withInstallAs(skill("review", "a.md"), "review")
	b := withOverrides(
		withPolicy(withInstallAs(skill("review", "b.md"), "review"), "override"),
		"p1/review",
	)
	c := withOverrides(skill("redundant", "c.md"), "p1/review")
	inputs := []PluginBundle{
		pb("p1", bundle([]plugin.BundleSkill{a}, nil)),
		pb("p2", bundle([]plugin.BundleSkill{b}, nil)),
		pb("p3", bundle([]plugin.BundleSkill{c}, nil)),
	}
	got, err := Aggregate(inputs)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, w := range got.Warnings {
		if w.Code == WarnOverrideTargetAlreadyDropped && w.SourceRef == "p3/redundant" && w.TargetRef == "p1/review" {
			found = true
		}
	}
	if !found {
		t.Errorf("expected override_target_already_dropped warning, got %+v", got.Warnings)
	}
}

// TestAggregate_OverrideChainLoadOrderForward: A overrides B, B overrides C,
// in forward load order [C, B, A] -> only A live; B and C tombstoned.
func TestAggregate_OverrideChainLoadOrderForward(t *testing.T) {
	c := withInstallAs(skill("svc", "c.md"), "svc")
	b := withOverrides(
		withPolicy(withInstallAs(skill("svc", "b.md"), "svc"), "override"),
		"pc/svc",
	)
	a := withOverrides(
		withPolicy(withInstallAs(skill("svc", "a.md"), "svc"), "override"),
		"pb/svc",
	)
	inputs := []PluginBundle{
		pb("pc", bundle([]plugin.BundleSkill{c}, nil)),
		pb("pb", bundle([]plugin.BundleSkill{b}, nil)),
		pb("pa", bundle([]plugin.BundleSkill{a}, nil)),
	}
	got, err := Aggregate(inputs)
	if err != nil {
		t.Fatalf("override chain forward: %v", err)
	}
	if len(got.Skills) != 1 {
		t.Fatalf("got %d skills, want 1 (only A live): %+v", len(got.Skills), got.Skills)
	}
	if got.Skills[0].SourcePlugin != "pa" {
		t.Errorf("winner = %s, want pa", got.Skills[0].SourcePlugin)
	}
}

// TestAggregate_OverrideChainLoadOrderReverse: [A, B, C] order. A clean,
// B doesn't collide (different install_as is the same "svc" but A is now
// live so B WOULD collide). Actually B claims overrides:[pa/svc] AND
// install_as=svc with policy=override, so B legitimately overrides A;
// then C overrides B. Result: only C live. This shows that load order
// is the only thing that matters for who wins the chain.
func TestAggregate_OverrideChainLoadOrderReverse(t *testing.T) {
	a := withInstallAs(skill("svc", "a.md"), "svc")
	b := withOverrides(
		withPolicy(withInstallAs(skill("svc", "b.md"), "svc"), "override"),
		"pa/svc",
	)
	c := withOverrides(
		withPolicy(withInstallAs(skill("svc", "c.md"), "svc"), "override"),
		"pb/svc",
	)
	inputs := []PluginBundle{
		pb("pa", bundle([]plugin.BundleSkill{a}, nil)),
		pb("pb", bundle([]plugin.BundleSkill{b}, nil)),
		pb("pc", bundle([]plugin.BundleSkill{c}, nil)),
	}
	got, err := Aggregate(inputs)
	if err != nil {
		t.Fatalf("chain reverse: %v", err)
	}
	if len(got.Skills) != 1 || got.Skills[0].SourcePlugin != "pc" {
		t.Errorf("expected only pc live, got %+v", got.Skills)
	}
}

// TestAggregate_SlashCommandCollision: any collision on the command
// token is a hard error, regardless of any policy declared.
func TestAggregate_SlashCommandCollision(t *testing.T) {
	a := slashCmd("doit", "doit", "a.md")
	b := slashCmd("doit-too", "doit", "b.md")
	inputs := []PluginBundle{
		pb("p1", bundle(nil, []plugin.BundleSlashCommand{a})),
		pb("p2", bundle(nil, []plugin.BundleSlashCommand{b})),
	}
	_, err := Aggregate(inputs)
	if err == nil {
		t.Fatal("expected slash command collision error")
	}
	for _, must := range []string{`"/doit"`, "p1/doit", "p2/doit-too", "cannot be safely composed"} {
		if !strings.Contains(err.Error(), must) {
			t.Errorf("error = %q, missing %q", err.Error(), must)
		}
	}
}

// TestAggregate_FivePluginsNamespaceDeterminism is the AC-driving test:
// 5+ plugins each contributing a skill named "reviewer" all resolve
// deterministically with namespace policy. We assert (a) all five are
// present with "<plugin>-reviewer" stems, (b) two runs over the same
// inputs produce equal MergedAssets, and (c) two runs over different
// permutations of the same inputs produce the same SET of assets (the
// PluginManager guarantees a load order, but we check that any
// permutation is internally deterministic).
func TestAggregate_FivePluginsNamespaceDeterminism(t *testing.T) {
	mkInputs := func(order []string) []PluginBundle {
		var ins []PluginBundle
		for _, name := range order {
			s := withInstallAs(skill("reviewer", name+".md"), "reviewer")
			ins = append(ins, pb(name, bundle([]plugin.BundleSkill{s}, nil)))
		}
		return ins
	}

	run1, err := Aggregate(mkInputs([]string{"plug-a", "plug-b", "plug-c", "plug-d", "plug-e"}))
	if err != nil {
		t.Fatal(err)
	}
	run2, err := Aggregate(mkInputs([]string{"plug-a", "plug-b", "plug-c", "plug-d", "plug-e"}))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(run1, run2) {
		t.Errorf("two runs over identical inputs differ:\nrun1: %+v\nrun2: %+v", run1, run2)
	}

	wantStems := []string{"plug-a-reviewer", "plug-b-reviewer", "plug-c-reviewer", "plug-d-reviewer", "plug-e-reviewer"}
	if len(run1.Skills) != 5 {
		t.Fatalf("got %d skills, want 5", len(run1.Skills))
	}
	for i, want := range wantStems {
		if run1.Skills[i].InstallFilename != want {
			t.Errorf("Skills[%d].InstallFilename = %q, want %q", i, run1.Skills[i].InstallFilename, want)
		}
	}

	// Different load order: same SET of resolved assets (sorted output
	// makes them compare-equal). Note: namespace policy is not load-
	// order-sensitive for the SET of outputs because every input has a
	// distinct plugin name and distinct namespaced stem.
	run3, err := Aggregate(mkInputs([]string{"plug-e", "plug-a", "plug-d", "plug-c", "plug-b"}))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(run1.Skills, run3.Skills) {
		t.Errorf("permutation produced different skills:\nrun1: %+v\nrun3: %+v", run1.Skills, run3.Skills)
	}
}

// TestAggregate_TaintedStemForcesNamespaceOnLaterArrivals: after a
// namespace-resolution pair, a third plugin arriving at the same
// requested stem must also namespace. Without this, the third plugin
// would silently claim the canonical name (which the resolution
// already removed from the live keyspace).
func TestAggregate_TaintedStemForcesNamespaceOnLaterArrivals(t *testing.T) {
	a := withInstallAs(skill("review", "a.md"), "review")
	b := withInstallAs(skill("review", "b.md"), "review")
	c := withInstallAs(skill("review", "c.md"), "review")
	inputs := []PluginBundle{
		pb("p1", bundle([]plugin.BundleSkill{a}, nil)),
		pb("p2", bundle([]plugin.BundleSkill{b}, nil)),
		pb("p3", bundle([]plugin.BundleSkill{c}, nil)),
	}
	got, err := Aggregate(inputs)
	if err != nil {
		t.Fatalf("tainted-stem namespacing: %v", err)
	}
	stems := []string{}
	for _, s := range got.Skills {
		stems = append(stems, s.InstallFilename)
	}
	want := []string{"p1-review", "p2-review", "p3-review"}
	if !reflect.DeepEqual(stems, want) {
		t.Errorf("stems = %v, want %v (third plugin must namespace too)", stems, want)
	}
}

// TestAggregate_TaintedStemRejectsErrorPolicy: an "error"-policy skill
// arriving at a previously contested stem is rejected even though the
// stem is no longer live.
func TestAggregate_TaintedStemRejectsErrorPolicy(t *testing.T) {
	a := withInstallAs(skill("review", "a.md"), "review")
	b := withInstallAs(skill("review", "b.md"), "review")
	c := withPolicy(withInstallAs(skill("review", "c.md"), "review"), "error")
	inputs := []PluginBundle{
		pb("p1", bundle([]plugin.BundleSkill{a}, nil)),
		pb("p2", bundle([]plugin.BundleSkill{b}, nil)),
		pb("p3", bundle([]plugin.BundleSkill{c}, nil)),
	}
	_, err := Aggregate(inputs)
	if err == nil {
		t.Fatal("expected error for tainted-stem with error policy")
	}
	for _, must := range []string{`"review"`, "previously contested", "p3/review", "conflict_policy=error"} {
		if !strings.Contains(err.Error(), must) {
			t.Errorf("error = %q, missing %q", err.Error(), must)
		}
	}
}

// TestAggregate_TaintedStemRejectsOverridePolicy: an "override"-policy
// skill arriving at a contested-but-empty stem cannot find a live target
// to override, so the algorithm rejects it with a clear message.
func TestAggregate_TaintedStemRejectsOverridePolicy(t *testing.T) {
	a := withInstallAs(skill("review", "a.md"), "review")
	b := withInstallAs(skill("review", "b.md"), "review")
	c := withOverrides(
		withPolicy(withInstallAs(skill("review", "c.md"), "review"), "override"),
		"p1/review",
	)
	inputs := []PluginBundle{
		pb("p1", bundle([]plugin.BundleSkill{a}, nil)),
		pb("p2", bundle([]plugin.BundleSkill{b}, nil)),
		pb("p3", bundle([]plugin.BundleSkill{c}, nil)),
	}
	_, err := Aggregate(inputs)
	if err == nil {
		t.Fatal("expected error for tainted-stem with override policy")
	}
	if !strings.Contains(err.Error(), "previously contested") {
		t.Errorf("error = %q, missing previously-contested mention", err.Error())
	}
}

// TestAggregate_NamespaceStemAmbiguity: the (foo/bar-baz, foo-bar/baz)
// case codex flagged. Both produce stem "foo-bar-baz" -> hard error.
func TestAggregate_NamespaceStemAmbiguity(t *testing.T) {
	a := withInstallAs(skill("bar-baz", "a.md"), "qux")
	b := withInstallAs(skill("baz", "b.md"), "qux")
	inputs := []PluginBundle{
		pb("foo", bundle([]plugin.BundleSkill{a}, nil)),
		pb("foo-bar", bundle([]plugin.BundleSkill{b}, nil)),
	}
	_, err := Aggregate(inputs)
	if err == nil {
		t.Fatal("expected namespace stem ambiguity error")
	}
	for _, must := range []string{`"foo-bar-baz"`, "foo/bar-baz", "foo-bar/baz", "ambiguous stem"} {
		if !strings.Contains(err.Error(), must) {
			t.Errorf("error = %q, missing %q", err.Error(), must)
		}
	}
}

// TestAggregate_DefensiveSelfOverride: the manifest validator rejects
// self-overrides, but Aggregate is also called with hand-built test
// inputs. The defensive check in applySkill must catch self-references
// to keep the algorithm honest.
func TestAggregate_DefensiveSelfOverride(t *testing.T) {
	s := plugin.BundleSkill{
		ID:        "x",
		Name:      "x",
		Path:      "x.md",
		Overrides: []string{"p1/x"},
	}
	inputs := []PluginBundle{pb("p1", bundle([]plugin.BundleSkill{s}, nil))}
	_, err := Aggregate(inputs)
	if err == nil {
		t.Fatal("expected defensive self-override error")
	}
	if !strings.Contains(err.Error(), "self-overrides are not permitted") {
		t.Errorf("error = %q", err.Error())
	}
}

// TestAggregate_PriorityDefault: nil priority -> 50; explicit 0 -> 0.
func TestAggregate_PriorityDefault(t *testing.T) {
	def := skill("def", "a.md") // nil priority
	zero := withPriority(skill("zero", "b.md"), 0)
	high := withPriority(skill("high", "c.md"), 75)
	inputs := []PluginBundle{
		pb("p1", bundle([]plugin.BundleSkill{def, zero, high}, nil)),
	}
	got, err := Aggregate(inputs)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range got.Skills {
		switch s.SourceID {
		case "def":
			if s.Priority != plugin.DefaultBundlePriority {
				t.Errorf("def priority = %d, want %d", s.Priority, plugin.DefaultBundlePriority)
			}
		case "zero":
			if s.Priority != 0 {
				t.Errorf("zero priority = %d, want 0 (explicit zero must be preserved)", s.Priority)
			}
		case "high":
			if s.Priority != 75 {
				t.Errorf("high priority = %d, want 75", s.Priority)
			}
		}
	}
}

// TestAggregate_TargetClientsPassthrough: nil stays nil; populated stays
// populated; explicit empty cannot reach this layer (validator rejects).
func TestAggregate_TargetClientsPassthrough(t *testing.T) {
	a := skill("a", "a.md") // nil clients = "all"
	b := withTargetClients(skill("b", "b.md"), "claude-code", "cursor")
	inputs := []PluginBundle{pb("p1", bundle([]plugin.BundleSkill{a, b}, nil))}
	got, err := Aggregate(inputs)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range got.Skills {
		switch s.SourceID {
		case "a":
			if s.TargetClients != nil {
				t.Errorf("a TargetClients = %v, want nil", s.TargetClients)
			}
		case "b":
			if !reflect.DeepEqual(s.TargetClients, []string{"claude-code", "cursor"}) {
				t.Errorf("b TargetClients = %v", s.TargetClients)
			}
		}
	}
}

// TestAggregate_SlashCommandsHappyPath: multiple plugins, distinct
// commands, sorted output.
func TestAggregate_SlashCommandsHappyPath(t *testing.T) {
	c1 := slashCmd("zoo", "zoo", "z.md")
	c2 := slashCmd("apple", "apple", "a.md")
	c3 := slashCmd("middle", "middle", "m.md")
	inputs := []PluginBundle{
		pb("p1", bundle(nil, []plugin.BundleSlashCommand{c1})),
		pb("p2", bundle(nil, []plugin.BundleSlashCommand{c2})),
		pb("p3", bundle(nil, []plugin.BundleSlashCommand{c3})),
	}
	got, err := Aggregate(inputs)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.SlashCommands) != 3 {
		t.Fatalf("got %d commands", len(got.SlashCommands))
	}
	wantOrder := []string{"apple", "middle", "zoo"}
	for i, want := range wantOrder {
		if got.SlashCommands[i].Command != want {
			t.Errorf("SlashCommands[%d].Command = %q, want %q", i, got.SlashCommands[i].Command, want)
		}
	}
}

// TestAggregate_SlashCommandsProvenance: the merged struct carries
// every relevant field from the manifest declaration.
func TestAggregate_SlashCommandsProvenance(t *testing.T) {
	prio := 30
	c := plugin.BundleSlashCommand{
		ID:            "x",
		Path:          "c.md",
		Command:       "doit",
		Title:         "Do It",
		Description:   "Performs the doing",
		Priority:      &prio,
		TargetClients: []string{"claude-code"},
		Tags:          []string{"automation"},
	}
	inputs := []PluginBundle{pb("plug", bundle(nil, []plugin.BundleSlashCommand{c}))}
	got, err := Aggregate(inputs)
	if err != nil {
		t.Fatal(err)
	}
	mc := got.SlashCommands[0]
	if mc.SourcePlugin != "plug" || mc.SourceID != "x" {
		t.Errorf("provenance broken: %s/%s", mc.SourcePlugin, mc.SourceID)
	}
	if mc.Title != "Do It" || mc.Description != "Performs the doing" {
		t.Errorf("Title/Description not propagated: %q / %q", mc.Title, mc.Description)
	}
	if mc.Priority != 30 {
		t.Errorf("Priority = %d", mc.Priority)
	}
	if !reflect.DeepEqual(mc.TargetClients, []string{"claude-code"}) {
		t.Errorf("TargetClients = %v", mc.TargetClients)
	}
}

// TestAggregate_DeterminismStress runs Aggregate many times over the
// same inputs to expose any map-iteration leaks. Output must be byte-
// identical (reflect.DeepEqual) across all runs.
func TestAggregate_DeterminismStress(t *testing.T) {
	mkInputs := func() []PluginBundle {
		// Mix: namespace renames, override applied, override missing,
		// slash commands, all in one bundle.
		a := withInstallAs(skill("review", "a.md"), "review")
		b := withOverrides(
			withPolicy(withInstallAs(skill("review", "b.md"), "review"), "override"),
			"pa/review",
		)
		c := withInstallAs(skill("scan", "c.md"), "scan")
		d := withInstallAs(skill("scan", "d.md"), "scan") // collides on "scan", default namespace
		e := withOverrides(skill("missing-target", "e.md"), "ghost/nope")

		cmds := []plugin.BundleSlashCommand{
			slashCmd("first", "first", "1.md"),
			slashCmd("second", "second", "2.md"),
		}
		return []PluginBundle{
			pb("pa", bundle([]plugin.BundleSkill{a, c}, []plugin.BundleSlashCommand{cmds[0]})),
			pb("pb", bundle([]plugin.BundleSkill{b}, nil)),
			pb("pc", bundle([]plugin.BundleSkill{d, e}, []plugin.BundleSlashCommand{cmds[1]})),
		}
	}

	first, err := Aggregate(mkInputs())
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		got, err := Aggregate(mkInputs())
		if err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		if !reflect.DeepEqual(first, got) {
			t.Fatalf("run %d differs from first run\nfirst: %+v\ngot:   %+v", i, first, got)
		}
	}
}

// TestAggregate_MultipleWarningsSorted exercises the warning sort
// stability: same warnings appear in the same order on every run.
func TestAggregate_MultipleWarningsSorted(t *testing.T) {
	// Two namespace renames + one override missing.
	a := withInstallAs(skill("dup", "a.md"), "dup")
	b := withInstallAs(skill("dup", "b.md"), "dup")
	c := withOverrides(skill("c", "c.md"), "ghost/nope", "ghost/nope2")
	inputs := []PluginBundle{
		pb("p1", bundle([]plugin.BundleSkill{a}, nil)),
		pb("p2", bundle([]plugin.BundleSkill{b}, nil)),
		pb("p3", bundle([]plugin.BundleSkill{c}, nil)),
	}
	first, err := Aggregate(inputs)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		got, _ := Aggregate(inputs)
		if !reflect.DeepEqual(first.Warnings, got.Warnings) {
			t.Fatalf("run %d warnings differ:\nfirst: %+v\ngot:   %+v", i, first.Warnings, got.Warnings)
		}
	}

	// Sorted order: namespace_rename (×2), override_target_missing (×2)
	codes := []WarningCode{}
	for _, w := range first.Warnings {
		codes = append(codes, w.Code)
	}
	want := []WarningCode{WarnNamespaceRename, WarnNamespaceRename, WarnOverrideTargetMissing, WarnOverrideTargetMissing}
	if !reflect.DeepEqual(codes, want) {
		t.Errorf("warning code order = %v, want %v", codes, want)
	}
}

// TestAggregate_PreservesUnrelatedFields exercises Title, Description,
// Tags pass-through on skills.
func TestAggregate_PreservesUnrelatedFields(t *testing.T) {
	s := plugin.BundleSkill{
		ID:          "x",
		Name:        "x",
		Path:        "x.md",
		Title:       "X-Skill",
		Description: "Performs X",
		Tags:        []string{"a", "b"},
	}
	got, err := Aggregate([]PluginBundle{pb("p1", bundle([]plugin.BundleSkill{s}, nil))})
	if err != nil {
		t.Fatal(err)
	}
	m := got.Skills[0]
	if m.Title != "X-Skill" || m.Description != "Performs X" {
		t.Errorf("Title/Description not propagated: %q / %q", m.Title, m.Description)
	}
	if !reflect.DeepEqual(m.Tags, []string{"a", "b"}) {
		t.Errorf("Tags = %v", m.Tags)
	}
}

// TestAggregate_OverrideAppliedReflectedInProvenance verifies
// OverridesApplied surfaces in the merged struct.
func TestAggregate_OverrideAppliedReflectedInProvenance(t *testing.T) {
	a := withInstallAs(skill("review", "a.md"), "review")
	b := withOverrides(
		withPolicy(withInstallAs(skill("review", "b.md"), "review"), "override"),
		"p1/review", "ghost/optional", // mix of applied and missing
	)
	inputs := []PluginBundle{
		pb("p1", bundle([]plugin.BundleSkill{a}, nil)),
		pb("p2", bundle([]plugin.BundleSkill{b}, nil)),
	}
	got, err := Aggregate(inputs)
	if err != nil {
		t.Fatal(err)
	}
	live := got.Skills[0]
	if !reflect.DeepEqual(live.OverridesApplied, []string{"p1/review"}) {
		t.Errorf("OverridesApplied = %v", live.OverridesApplied)
	}
	if !reflect.DeepEqual(live.OverridesMissing, []string{"ghost/optional"}) {
		t.Errorf("OverridesMissing = %v", live.OverridesMissing)
	}
	// And there should be a missing-target warning for ghost/optional.
	found := false
	for _, w := range got.Warnings {
		if w.Code == WarnOverrideTargetMissing && w.TargetRef == "ghost/optional" {
			found = true
		}
	}
	if !found {
		t.Errorf("expected ghost/optional missing warning, got %+v", got.Warnings)
	}
}
