//go:build darwin || linux

package singleshot

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// engineRoots returns every directory a run's engine executed in, observed from
// the repository state the engine itself recorded.
func (f *singleShotFixture) engineRoots(t *testing.T) []string {
	t.Helper()
	return f.engineWitness(t, "roots")
}

func (f *singleShotFixture) engineModes(t *testing.T) []string {
	t.Helper()
	return f.engineWitness(t, "modes")
}

// engineWitness reads the engine's newline-delimited records. Preserve spaces,
// tabs and empty values; only the final record terminator is removed.
func (f *singleShotFixture) engineWitness(t *testing.T, name string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.evidence, name))
	if err != nil {
		t.Fatalf("engine %s observation: %v", name, err)
	}
	return singleShotWitnessLines(raw)
}

func singleShotWitnessLines(raw []byte) []string {
	if len(raw) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
}

func (f *singleShotFixture) taskStatus(t *testing.T) string {
	t.Helper()
	return f.object(t, "tasks", "get", "--task-id", f.task)["status"].(string)
}

// assertProvisionedWorkspace proves the run executed in a provisioned checkout
// under WEFT_RUNTIME_DIR, never in the operator's source checkout.
func (f *singleShotFixture) assertProvisionedWorkspace(t assertionReporter, roots []string) {
	t.Helper()
	if len(roots) == 0 {
		t.Fatalf("%v", "no engine invocation recorded")
	}
	canonicalRuntime, err := filepath.EvalSymlinks(f.runtime)
	if err != nil {
		t.Fatalf("%v", err)
	}
	canonicalSource, err := filepath.EvalSymlinks(f.root)
	if err != nil {
		t.Fatalf("%v", err)
	}
	for _, root := range roots {
		canonicalRoot := canonicalObservedPath(t, root)
		if pathWithin(canonicalRoot, canonicalSource) {
			t.Fatalf("engine executed in the operator checkout: %s", root)
		}
		workspaces := filepath.Join(canonicalRuntime, "workspaces")
		if canonicalRoot == workspaces || !pathWithin(canonicalRoot, workspaces) {
			t.Fatalf("engine executed outside the owned runtime: %s", root)
		}
	}
}

// canonicalObservedPath resolves symlinks through the surviving prefix when a
// successful run has already removed its workspace. The engine records pwd -P
// at observation time, so removed suffixes did not contain logical aliases.
func canonicalObservedPath(t assertionReporter, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return resolved
	}
	if !os.IsNotExist(err) {
		t.Fatalf("resolve engine root %q: %v", path, err)
	}
	// An existing dangling symlink or an unreadable path is not a removed suffix.
	if _, statErr := os.Lstat(path); !os.IsNotExist(statErr) {
		t.Fatalf("resolve engine root %q: %v", path, err)
	}
	parent := filepath.Dir(path)
	if parent == path {
		t.Fatalf("no surviving ancestor for engine root %q: %v", path, err)
	}
	return filepath.Join(canonicalObservedPath(t, parent), filepath.Base(path))
}

// assertGateEvaluated requires exactly one confirmed first-attempt pass for
// this fixture's gate and edge. Product retries can emit later evaluations, but
// these success scenarios expect no revision or repeated visit to the edge.
func assertGateEvaluated(t assertionReporter, out, gate, edge string) {
	t.Helper()
	assertGateOutcome(t, out, gate, edge, "passed")
}

func assertGateOutcome(t assertionReporter, out, gate, edge, outcome string) {
	t.Helper()
	lines := findLines(parseWire(out), "gate", gate)
	if len(lines) != 1 {
		t.Fatalf("expected exactly one gate %q record, got %d:\n%s", gate, len(lines), out)
	}
	for _, line := range lines {
		if line.get("evaluation_attempt") != "1" {
			t.Errorf("gate %q evaluation attempt=%q want 1: %s", gate, line.get("evaluation_attempt"), line.raw)
		}
		if line.get("edge") != edge {
			t.Errorf("gate %q evaluated on edge %q want %q", gate, line.get("edge"), edge)
		}
		if line.get("audit") != "confirmed" {
			t.Errorf("gate %q record was not confirmed: %s", gate, line.raw)
		}
		if line.get("outcome") != outcome {
			t.Errorf("gate %q outcome=%q want %q: %s", gate, line.get("outcome"), outcome, line.raw)
		}
	}
}

// assertGateRows reads the persisted gate evaluation record through the CLI and
// requires exactly one row per named gate with the expected outcome. This is
// repository-state evidence independent of the live wire lines.
// gateRowEvaluatedPass reads evaluated_pass for one gate from the persisted
// audit, which is where completion evidence is decided. The dispatch line
// carries the reason, not this field. It returns "absent" when unset.
func gateRowEvaluatedPass(t *testing.T, f *singleShotFixture, gate string) string {
	t.Helper()
	raw := f.must(t, "tasks", "list_gate_evaluations", "--task-id", f.task)
	var envelope struct {
		Rows []struct {
			GateName      string `json:"gate_name"`
			EvaluatedPass *bool  `json:"evaluated_pass"`
		} `json:"gate_evaluations"`
	}
	if err := json.Unmarshal([]byte(raw), &envelope); err != nil {
		t.Fatalf("gate evaluation envelope: %v\n%s", err, raw)
	}
	for _, row := range envelope.Rows {
		if row.GateName == gate {
			if row.EvaluatedPass == nil {
				return "absent"
			}
			return fmt.Sprint(*row.EvaluatedPass)
		}
	}
	t.Fatalf("no persisted %s row\n%s", gate, raw)
	return ""
}

func assertGateRows(t *testing.T, f *singleShotFixture, want map[string]string) {
	t.Helper()
	raw := f.must(t, "tasks", "list_gate_evaluations", "--task-id", f.task)
	var envelope struct {
		Rows []struct {
			GateName   string `json:"gate_name"`
			Outcome    string `json:"outcome"`
			Policy     string `json:"policy_action"`
			Evaluation string `json:"evaluation_id"`
		} `json:"gate_evaluations"`
	}
	if err := json.Unmarshal([]byte(raw), &envelope); err != nil {
		t.Fatalf("gate evaluation envelope: %v\n%s", err, raw)
	}
	seen := map[string]int{}
	for _, row := range envelope.Rows {
		seen[row.GateName]++
		if row.Evaluation == "" {
			t.Errorf("gate %s row has no evaluation id", row.GateName)
		}
		if expected, ok := want[row.GateName]; ok && row.Outcome != expected {
			t.Errorf("gate %s persisted outcome=%q want %q", row.GateName, row.Outcome, expected)
		}
	}
	for gate := range want {
		if seen[gate] != 1 {
			t.Errorf("gate %s has %d persisted rows, want 1\n%s", gate, seen[gate], raw)
		}
	}
}

// assertBundledOnlyProvider proves the run's active inventory has exactly one
// gate-providing provider and that it is the bundled weft-local plugin, so the
// workflow's gates resolve through the bundled plugin alone.
func (f *singleShotFixture) assertBundledOnlyProvider(t *testing.T) {
	t.Helper()
	raw := f.must(t, "plugin", "list", "-o", "json")
	var entries []struct {
		Name               string         `json:"name"`
		Source             string         `json:"source"`
		Status             string         `json:"status"`
		ContributionCounts map[string]int `json:"contribution_counts"`
	}
	if err := json.Unmarshal([]byte(raw), &entries); err != nil {
		t.Fatalf("plugin inventory: %v\n%s", err, raw)
	}
	var providers []string
	for _, entry := range entries {
		if entry.Status != "enabled" || entry.ContributionCounts["gates"] == 0 {
			continue
		}
		providers = append(providers, entry.Name+"/"+entry.Source)
		if entry.Name != "weft-local" || entry.Source != "bundled" {
			t.Errorf("gate-providing provider is not the bundled plugin: %s (source=%s)", entry.Name, entry.Source)
		}
	}
	if len(providers) != 1 {
		t.Fatalf("gate-providing providers=%v; want exactly the bundled plugin\n%s", providers, raw)
	}
}

// TestSingleShotHappyPath proves AC1: a scripted engine that edits a file and
// commits produces that commit in the run's checkout, the task reads back
// delivered, and every gate bound to a workflow transition is reported
// evaluated from the CLI's live gate lines.
func TestSingleShotHappyPath(t *testing.T) {
	f := newSingleShotFixture(t, "commit")
	beforeHead := singleShotGit(t, f.root, "rev-parse", "HEAD")
	out, stderr, code := f.observedDispatch(t, "happy-path")
	if code != 0 {
		t.Fatalf("dispatch exit=%d:\nstdout:\n%s\nstderr:\n%s", code, out, stderr)
	}
	assertTerminal(t, out, "completed", 0)
	if got := f.taskStatus(t); got != "delivered" {
		t.Fatalf("task status=%q want delivered", got)
	}
	f.assertProvisionedWorkspace(t, f.engineRoots(t))
	f.assertSourceUntouched(t)

	// The retained result branch/head the CLI printed must really hold the
	// engine's commit.
	validated := findLines(parseWire(out), "result", "validated")
	if len(validated) != 1 {
		t.Fatalf("expected one validated result line, got %d:\n%s", len(validated), out)
	}
	ref, base, head := validated[0].get("ref"), validated[0].get("base"), validated[0].get("head")
	for _, field := range []struct{ name, value string }{{"ref", ref}, {"base", base}, {"head", head}} {
		if field.value == "" {
			t.Fatalf("result line omitted %s: %s", field.name, validated[0].raw)
		}
	}
	if head == base {
		t.Fatalf("happy path delivered no new commit: base=%s head=%s", base, head)
	}
	if got := singleShotGit(t, f.root, "rev-parse", ref); got != head {
		t.Errorf("retained branch %s is %s, printed head is %s", ref, got, head)
	}
	if got := singleShotGit(t, f.root, "show", ref+":result.txt"); !strings.Contains(got, "fixture result") {
		t.Errorf("retained commit lost the engine's content: %q", got)
	}
	if beforeHead == head {
		t.Error("the run's checkout head equals the source head")
	}

	// Every bound gate reports its coverage and persists an audit row.
	f.assertBundledOnlyProvider(t)
	assertGateOutcome(t, out, "acceptance_check", "working->gate_check", "not_applicable")
	assertGateEvaluated(t, out, "verification", "gate_check->delivered")
	assertGateRows(t, f, map[string]string{"acceptance_check": "not_applicable", "verification": "passed"})
	acceptance := findLines(parseWire(out), "gate", "acceptance_check")
	if len(acceptance) != 1 || !strings.HasPrefix(acceptance[0].get("gate_reason"), "AC not evaluated.") || acceptance[0].get("policy") != "continue" {
		t.Fatalf("path-free acceptance omitted its evidence scope: %v\n%s", acceptance, out)
	}
	if got := gateRowEvaluatedPass(t, f, "acceptance_check"); got != "absent" {
		t.Fatalf("path-free acceptance persisted evaluated_pass=%s, want absent", got)
	}
	roster := findLines(parseWire(out), "mode", "workflow")
	if len(roster) != 1 {
		t.Fatalf("expected one workflow roster line:\n%s", out)
	}
	for _, gate := range []string{"acceptance_check", "verification"} {
		if !strings.Contains(roster[0].get("gates"), gate) {
			t.Errorf("gate roster %s omits %s", roster[0].get("gates"), gate)
		}
	}
	if modes := f.engineModes(t); len(modes) != 2 {
		t.Errorf("engine invocations=%v want one per work state", modes)
	}
}

// TestSingleShotNoOpRefused proves AC2: a scripted engine that changes nothing
// cannot reach completed, and the run ends in a typed non-completed outcome
// naming the failed check.
func TestSingleShotNoOpRefused(t *testing.T) {
	t.Run("watchdog", testCLIProgress)
	t.Run("dispatch", testSingleShotNoOpRefused)
}

func testSingleShotNoOpRefused(t *testing.T) {
	f := newSingleShotFixture(t, "no-op")
	beforeHead := singleShotGit(t, f.root, "rev-parse", "HEAD")
	out, stderr, code := f.observedDispatch(t, "no-op-refused")
	if code == 0 {
		t.Fatalf("no-op run exited 0:\nstdout:\n%s\nstderr:\n%s", out, stderr)
	}
	assertTerminal(t, out, "escalated", code)
	if t.Failed() {
		// The outcome token alone cannot say why a run missed its refusal: the
		// typed cause is on stderr and the gate and terminal records on stdout.
		t.Logf("no-op run exit=%d:\nstdout:\n%s\nstderr:\n%s", code, out, stderr)
	}
	if got := f.taskStatus(t); got == "completed" || got == "delivered" {
		t.Fatalf("no-op run reached completed (status=%q)", got)
	}
	if len(findLines(parseWire(out), "result", "validated")) != 0 {
		t.Errorf("no-op run claimed a delivered result:\n%s", out)
	}
	// The failed check is named in the run output: the managed completion
	// evidence violation that a no-change run must satisfy.
	findings := findLines(parseWire(out), "type", "completion_evidence")
	if len(findings) == 0 {
		t.Fatalf("run output did not name the failed completion_evidence check:\n%s", out)
	}
	if !strings.Contains(out+stderr, "managed run produced no commits") {
		t.Errorf("failed check diagnostic missing from run output:\n%s\n%s", out, stderr)
	}
	f.assertProvisionedWorkspace(t, f.engineRoots(t))
	f.assertSourceUntouched(t)
	if got := singleShotGit(t, f.root, "rev-parse", "HEAD"); got != beforeHead {
		t.Errorf("no-op run changed the source checkout: %s -> %s", beforeHead, got)
	}
}

// TestSingleShotUnavailableGate proves AC3: a workflow binding a gate with no
// route blocks or follows its declared on_unavailable policy; it never passes
// silently, and the outcome names the gate.
func TestSingleShotUnavailableGate(t *testing.T) {
	t.Run("fail", func(t *testing.T) {
		f := newSingleShotScenario(t, "commit", unavailableGateWorkflow("fail"))
		out, stderr, code := f.run(t, f.dispatchArgs()...)
		if code == 0 {
			t.Fatalf("unavailable gate passed silently:\n%s", out)
		}
		assertTerminal(t, out, "gate_refused", code)
		if got := f.taskStatus(t); got != "blocked" {
			t.Fatalf("declared fail policy produced status=%q want blocked", got)
		}
		line := assertUnavailableGate(t, out, "fail")
		if line.get("class") != "unresolved" || line.get("reason") != "provider_unavailable" {
			t.Errorf("unavailability was not classified: %s", line.raw)
		}
		// The terminal failure names the gate AND its class/effective action, so a
		// blocking outcome cannot be a bare "unavailable" with no policy.
		for _, want := range []string{"fixture_unroutable", "unavailability_class=unresolved", "policy_action=fail"} {
			if !strings.Contains(stderr+out, want) {
				t.Errorf("blocking outcome omitted %q:\nstdout:\n%s\nstderr:\n%s", want, out, stderr)
			}
		}
		f.assertProvisionedWorkspace(t, f.engineRoots(t))
	})
	t.Run("allow_if_unresolved", func(t *testing.T) {
		f := newSingleShotScenario(t, "commit", unavailableGateWorkflow("allow_if_unresolved"))
		f.env = append(f.env, "SS_RESULT_PATH=output/result.txt")
		f.must(t, "tasks", "update", "--task-id", f.task, "--update-fields", `{"acceptance_criteria":"output/result.txt records the fixture result"}`)
		out, stderr, code := f.run(t, f.dispatchArgs()...)
		if code != 0 {
			t.Fatalf("declared allow_if_unresolved policy did not continue: exit=%d\n%s\n%s", code, out, stderr)
		}
		assertTerminal(t, out, "completed", 0)
		if got := f.taskStatus(t); got != "delivered" {
			t.Fatalf("allow_if_unresolved produced status=%q", got)
		}
		// Continuing is not the same as passing: the persisted record must still be
		// an unavailable, unanswered evaluation carrying the declared action.
		line := assertUnavailableGate(t, out, "pass")
		if line.get("outcome") == "passed" {
			t.Errorf("unavailable gate was recorded as passed: %s", line.raw)
		}
		assertGateRows(t, f, map[string]string{"acceptance_check": "passed", "fixture_unroutable": "unavailable"})
		acceptance := findLines(parseWire(out), "gate", "acceptance_check")
		if len(acceptance) != 1 || !strings.Contains(acceptance[0].get("gate_reason"), "Compared 1 named path") {
			t.Fatalf("acceptance should report its checked path scope: %v\n%s", acceptance, out)
		}
		if got := gateRowEvaluatedPass(t, f, "acceptance_check"); got != "true" {
			t.Fatalf("acceptance should supply the sole evaluated pass: persisted evaluated_pass=%s", got)
		}
		f.assertProvisionedWorkspace(t, f.engineRoots(t))
	})
}

// assertUnavailableGate requires exactly one unavailable, unanswered record for
// the unroutable gate with the declared effective action.
func assertUnavailableGate(t *testing.T, out, wantAction string) wireLine {
	t.Helper()
	lines := findLines(parseWire(out), "gate", "fixture_unroutable")
	if len(lines) != 1 {
		t.Fatalf("expected exactly one unroutable gate record, got %d:\n%s", len(lines), out)
	}
	line := lines[0]
	if line.get("outcome") != "unavailable" || line.get("policy") != wantAction {
		t.Fatalf("gate record=%s want outcome=unavailable policy=%s", line.raw, wantAction)
	}
	if line.get("audit") != "confirmed" {
		t.Errorf("unavailable gate record was not confirmed: %s", line.raw)
	}
	if !strings.Contains(out, "evaluation=unanswered no_verdict=true") {
		t.Errorf("unavailable gate did not disclose its unanswered verdict:\n%s", out)
	}
	return line
}

// TestSingleShotPluginIndependence proves AC4: the happy path also passes with
// an installed cloud plugin fixture listed in plugins_disabled and no reachable
// control plane or credential.
func TestSingleShotPluginIndependence(t *testing.T) {
	f := newSingleShotFixture(t, "commit")
	cloud := filepath.Join(f.home, ".weft", "plugins", "fixture-cloud")
	witness := filepath.Join(f.evidence, "cloud-start")
	singleShotWrite(t, filepath.Join(cloud, "plugin.yaml"),
		"name: fixture-cloud\nversion: 1.0.0\ntransport: stdio\nbinary: bin/cloud\nconsumes_credentials: true\ncomponents:\n  daemon:\n    enabled: true\n    capabilities:\n      - name: daemon:worker-operator\n        category: worker\n        trust: cloud\n", 0600)
	singleShotWrite(t, filepath.Join(cloud, "bin", "cloud"),
		"#!/bin/sh\necho invoked >> "+singleShotShellQuote(witness)+"\nexit 1\n", 0700)
	singleShotWrite(t, filepath.Join(f.root, ".weft", "config.json"),
		`{"plugins_disabled":["fixture-cloud"]}`, 0600)
	singleShotGit(t, f.root, "add", ".weft/config.json")
	singleShotGit(t, f.root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "disabled cloud fixture")
	f.repoBefore = f.snapshotSource(t)

	// The startup tripwire's own positive control: the cloud binary must be
	// observable when invoked, so its absence after the run is meaningful.
	probe := exec.CommandContext(t.Context(), filepath.Join(cloud, "bin", "cloud"))
	probe.Env = f.env
	probeRaw, probeErr := probe.CombinedOutput()
	if probeErr == nil {
		t.Fatal("cloud startup tripwire did not refuse")
	}
	if _, err := os.Stat(witness); err != nil {
		t.Fatalf("cloud startup witness positive control missing: %v (probe out=%s)", err, probeRaw)
	}
	if err := os.Remove(witness); err != nil {
		t.Fatal(err)
	}

	inventory := f.must(t, "plugin", "list", "-o", "json")
	var entries []struct{ Name, Status string }
	if err := json.Unmarshal([]byte(inventory), &entries); err != nil {
		t.Fatal(err)
	}
	disabled := false
	for _, entry := range entries {
		if entry.Name == "fixture-cloud" && entry.Status == "disabled" {
			disabled = true
		}
	}
	if !disabled {
		t.Fatalf("installed cloud fixture is not disabled: %s", inventory)
	}

	out, stderr, code := f.run(t, f.dispatchArgs()...)
	if code != 0 {
		t.Fatalf("offline dispatch exit=%d:\n%s\n%s", code, out, stderr)
	}
	assertTerminal(t, out, "completed", 0)
	if got := f.taskStatus(t); got != "delivered" {
		t.Fatalf("task status=%q want delivered", got)
	}
	assertGateOutcome(t, out, "acceptance_check", "working->gate_check", "not_applicable")
	assertGateEvaluated(t, out, "verification", "gate_check->delivered")
	f.assertProvisionedWorkspace(t, f.engineRoots(t))

	urls := f.engineWitness(t, "api-urls")
	if len(urls) == 0 {
		t.Fatal("engine API URL observation is empty")
	}
	for _, url := range urls {
		if url != "api=" && url != "worker=" {
			t.Errorf("engine inherited a control-plane routing variable: %q", url)
		}
	}

	f.assertSourceUntouched(t)
	if raw, err := os.ReadFile(witness); err == nil {
		t.Errorf("disabled cloud plugin was launched during the run: %s", raw)
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func singleShotShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}
