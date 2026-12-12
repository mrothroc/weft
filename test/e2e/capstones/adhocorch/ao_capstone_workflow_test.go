//go:build darwin || linux

package adhocorch

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// aoStockProcess names the bundled lifecycle a project selects when it ships no
// tier-1 workflow: the sdlc-contract software-engineering process, whose initial
// state is "todo" and whose non-design corridor has no artifact outputs.
const aoStockProcess = "software-engineering"

// aoProcessYAML is the fixture workflow. Tier 1 (project policy) declares state
// metadata, per-stage execution settings and artifact hooks — never a gate body:
// gate implementations belong to the plugin, so the gates section names only.
//
// The graph mirrors the shipped software-engineering design corridor
// (needs_design -> design_ready -> design_resume -> design_claimed ->
// implement_design -> verified) so the status projections, claim targets and
// artifact hooks the storage owner derives stay the shape they have in
// production. Two deliberate differences:
//
//   - the initial state is needs_design, so a task created in "todo" resolves
//     through the plugin's initial-state answer instead of the plain
//     claimed -> in_progress path (no state is named "todo" here);
//   - every work state names its engine, model and effort, which is what makes
//     the design/review/implement settings observable at the process boundary.
//
// The persisted in_progress status has its own legal completion edge to the
// verified success terminal, separately from the gated execution-route edges.
//
// needs_design     codex, effort high, owns the design session
// design_ready     pi (a different engine), independent_of the design stage
// implement_design codex again, resuming the design session at effort medium
//
// Status projections follow the same rule core enforces
// (core/process.ValidateStatusProjections, reached through
// workflowStateIntents): a route state projects onto a PUBLIC status and never
// onto another route, and no projected target may itself declare a
// status_projection. So design_resume projects ready_for_implementation while
// the ready_for_implementation STATE stays projection-free — it is the range
// end, not a route — and its intent stays empty, which is what leaves the task
// status at ready_for_implementation when a range run stops there.
const aoProcessYAML = e2eutil.OrchestrationWorkflow

// aoRefusalYAML derives the fixture workflow with a planted gate whose name no
// active plugin declares; the graph stays identical to aoProcessYAML.
//
// allow_unresolved tolerates the ABSENCE of a declaration — the check is still
// evaluated, finds no callable route, and the binding's policy turns that into a
// refusal. The binding sits on
// design_ready -> design_resume so the refusal fires right after the independent
// review stage, keeping the scenario cheap.
func aoRefusalYAML() string {
	withBinding := strings.Replace(aoProcessYAML,
		"gate_bindings:\n",
		"gate_bindings:\n"+
			"  - transition: {from: design_ready, to: design_resume}\n"+
			"    gate: fixture_ao_unroutable\n"+
			"    allow_unresolved: \"fixture intentionally declares no callable provider\"\n"+
			"    on_unavailable: fail\n"+
			"    auto: true\n", 1)
	return strings.Replace(withBinding, "gates:\n", "gates:\n  fixture_ao_unroutable: {}\n", 1)
}

func aoEvaluatedRefusalYAML() string {
	withBinding := strings.Replace(aoProcessYAML, "gate_bindings:\n",
		"gate_bindings:\n"+
			"  - transition: {from: design_ready, to: design_resume}\n"+
			"    gate: design_review\n"+
			"    auto: true\n", 1)
	return strings.Replace(withBinding, "gates:\n", "gates:\n  design_review: {}\n", 1)
}

func aoInstallRejectingReview(t *testing.T, f aoFixture) {
	t.Helper()
	dir := filepath.Join(f.root, ".weft", "plugins", "ao-review")
	const binary = "reject-approved-artifact"
	aoWrite(t, filepath.Join(dir, "plugin.yaml"), `name: ao-review
version: 0.1.0
transport: stdio
binary: reject-approved-artifact
components:
  review:
    enabled: true
    handles_gate_types: [design_review]
    config:
      review_kind_by_type:
        design_review: [change]
`, 0600)
	build := exec.CommandContext(t.Context(), "go", "build", "-o", filepath.Join(dir, binary), "./test/e2e/testdata/gate-provider")
	build.Dir = e2eutil.FindRepoRoot()
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build review fixture: %v\n%s", err, out)
	}
}

// aoDaemonYAML declares both engines the fixture uses. Only built-in adapters are
// creatable on the foreground dispatch surface, and naming them here is what
// gives each engine its configured default model.
const aoDaemonYAML = e2eutil.OrchestrationDaemonConfig

// aoSeedProject writes a committed, buildable project whose HEAD already carries
// the workflow, the daemon configuration and the acceptance target. The bundled
// verification gate compiles the changed packages of a provisioned checkout, so
// the fixture is a real Go module.
//
// An empty processYAML leaves the project with no tier-1 workflow at all, so the
// run resolves the bundled default definition (ADR 0009); that is how an arm
// exercises the shipped corridor instead of one this fixture authored.
func aoSeedProject(t *testing.T, root, processYAML string) {
	t.Helper()
	aoWrite(t, filepath.Join(root, "go.mod"), "module example.invalid/ao-fixture\n\ngo 1.24.0\n", 0600)
	aoWrite(t, filepath.Join(root, "ao.go"), "package fixture\n\n// Answer is the fixture's compiled behaviour.\nfunc Answer() int { return 1 }\n", 0600)
	aoWrite(t, filepath.Join(root, "ao_test.go"), "package fixture\n\nimport \"testing\"\n\nfunc TestAnswer(t *testing.T) {\n\tif Answer() != 1 {\n\t\tt.Fatal(Answer())\n\t}\n}\n", 0600)
	aoWrite(t, filepath.Join(root, "ao-result.txt"), "base\n", 0600)
	// .weft/plugins holds a project-local plugin installation: it is an input to
	// the run, not work the run produced, so it must not read as an untracked
	// change in the provisioned workspace.
	aoWrite(t, filepath.Join(root, ".gitignore"), ".weft/*.db\n.weft/*.db-*\n.weft/run-sessions/\n.weft/plugins/\n", 0600)
	if processYAML != "" {
		aoWrite(t, filepath.Join(root, ".weft", "process.yaml"), processYAML, 0600)
	}
	aoWrite(t, filepath.Join(root, ".weft", "daemon.yaml"), aoDaemonYAML, 0600)

	if result := aoGit(t, root, "init", "-q", "-b", "main"); result.code != 0 {
		t.Fatalf("git init: %s", result)
	}
	if result := aoGit(t, root, "add", "."); result.code != 0 {
		t.Fatalf("git add: %s", result)
	}
	if result := aoGit(t, root,
		"-c", "user.name=AOFixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false",
		"commit", "-qm", "fixture base"); result.code != 0 {
		t.Fatalf("git commit: %s", result)
	}
	workflow := filepath.Join(root, ".weft", "process.yaml")
	if processYAML == "" {
		if _, err := os.Stat(workflow); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("fixture must carry no tier-1 workflow, but %s exists", workflow)
		}
	} else if _, err := os.Stat(workflow); err != nil {
		t.Fatalf("fixture workflow is missing from the committed tree: %v", err)
	}
}
