//go:build darwin || linux

package processtest

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/testutil/gitfixture"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/nativecapture"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

const cliRangeWorkflow = `process: {name: opaque}
initial: alpha
states:
 - {name: alpha, executor_action: transform}
 - {name: beta, executor_action: transform}
 - {name: in_progress}
 - {name: omega, terminal: true, terminal_kind: success}
transitions:
 - {from: alpha, to: [beta]}
 - {from: beta, to: [omega]}
 - {from: omega, to: [in_progress]}
 - {from: in_progress, to: [omega]}
`

func TestTasksDispatchRangeUsesLocalPlugin(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	t.Setenv("WEFT_DB", "")
	t.Setenv("WEFT_PROJECT_ROOT", "")
	t.Setenv("WEFT_WORKSPACE", "")
	t.Setenv("WEFT_WORKER_CREDENTIAL", "")
	t.Setenv("WEFT_WORKER_API_URL", "")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("WEFT_CLI_DISABLE_PLUGIN_SKEW_DIAGNOSTICS", "1")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cliFixtureGit(t, root, "init", "-q", "-b", "main")
	if err = os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	settingsWrite(t, filepath.Join(root, ".weft", "process.yaml"), cliRangeWorkflow)
	settingsWrite(t, filepath.Join(root, ".weft", "config.json"), `{}`)
	settingsWrite(t, filepath.Join(root, ".weft", "daemon.yaml"), "executors:\n - name: codex\n   adapter: codex\n   max_concurrent: 1\n")
	settingsWrite(t, filepath.Join(root, ".gitignore"), ".weft/\n")
	settingsWrite(t, filepath.Join(root, "source.txt"), "initial\n")
	cliFixtureGit(t, root, "add", ".")
	cliFixtureGit(t, root, "add", "-f", ".weft/process.yaml")
	cliFixtureGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "range fixture")
	dir := t.TempDir()
	capture := filepath.Join(dir, "invocations")
	binary := filepath.Clean(filepath.Join(dir, "codex"))
	script := `#!/bin/sh
set -eu
cat >/dev/null
pwd >> "${0%/*}/invocations"
printf 'range work\n' >> source.txt
git -c user.name=Fixture -c user.email=fixture@example.invalid commit -qam range
`
	// The foreground path dispatches through the in-process codex executor, which
	// carries the readiness probe; answer `codex login status` before recording.
	executortest.WriteFakeEngine(t, binary, executortest.WithReadinessArgv(script, "login", "status"))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	project := disabledResultID(t, disabledCLI(t, root, "projects", "create", "--name", "opaque range"))
	task := disabledResultID(t, disabledCLI(t, root, "tasks", "create", "--project-id", project, "--name", "bounded work", "--description", "opaque fixture work"))
	testBinary, err := cliartifact.CLIExecutable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, testBinary, "-test.run=^TestDisabledPluginCLIChild$", "--", "--disabled-policy-cli", "tasks", "dispatch", task, "--placement", "adhoc", "--executor", "codex", "--stage-range", "alpha..beta")
	cmd.Dir = root
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("local ranged CLI: %v\n%s", err, output)
	}
	if !strings.Contains(string(output), "outcome=range_completed") || !strings.Contains(string(output), "validated") {
		t.Fatalf("missing scoped delivery: %s", output)
	}
	raw, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	if len(strings.Fields(string(raw))) != 1 {
		t.Fatalf("End work executed: %s", raw)
	}
	db, err := sql.Open("sqlite", filepath.Join(root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var handoff []byte
	if err = db.QueryRow(`SELECT handoff_json FROM run_states`).Scan(&handoff); err != nil {
		t.Fatal(err)
	}
	var h struct{ End, Phase string }
	if err = json.Unmarshal(handoff, &h); err != nil {
		t.Fatal(err)
	}
	if h.End != "beta" || h.Phase != "ready" {
		t.Fatalf("local handoff=%s", handoff)
	}
	taskResult := disabledCLI(t, root, "tasks", "get", task)
	serialized, err := json.Marshal(taskResult)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(serialized, []byte(`"status":"done"`)) {
		t.Fatalf("range completed provider task: %s", serialized)
	}
}

func TestTasksDispatchChainedRangesReleaseLocalGuard(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	for _, key := range []string{"WEFT_DB", "WEFT_PROJECT_ROOT", "WEFT_WORKSPACE", "WEFT_WORKER_CREDENTIAL", "WEFT_WORKER_API_URL", "WEFT_API_TOKEN", "WEFT_AUTH_TOKEN", "WEFT_REFRESH_TOKEN", "WEFT_AUTH_TOKEN_PATH"} {
		t.Setenv(key, "")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("WEFT_CLI_DISABLE_PLUGIN_SKEW_DIAGNOSTICS", "1")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cliFixtureGit(t, root, "init", "-q", "-b", "main")
	if err = os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	workflow := `process: {name: opaque}
initial: alpha
states:
 - {name: alpha, executor_action: compose, execution: {model: model-a, options: {effort: high}, session_affinity: alpha}}
 - {name: checkpoint}
 - {name: beta, executor_action: apply, execution: {model: model-b, options: {effort: medium}, session_affinity: alpha}}
 - {name: in_progress}
 - {name: omega, terminal: true, terminal_kind: success}
transitions:
 - {from: alpha, to: [checkpoint]}
 - {from: checkpoint, to: [beta]}
 - {from: beta, to: [omega]}
 - {from: omega, to: [in_progress]}
 - {from: in_progress, to: [omega]}
gate_bindings:
 - {transition: {from: alpha, to: checkpoint}, gate: verification, auto: true}
 - {transition: {from: beta, to: omega}, gate: verification, auto: true}
gates: {verification: {}}
`
	settingsWrite(t, filepath.Join(root, ".weft", "process.yaml"), workflow)
	settingsWrite(t, filepath.Join(root, ".weft", "config.json"), `{}`)
	settingsWrite(t, filepath.Join(root, ".weft", "daemon.yaml"), "executors:\n - name: codex\n   adapter: codex\n   max_concurrent: 1\n")
	settingsWrite(t, filepath.Join(root, ".gitignore"), ".weft/\napp-provider.json\n")
	settingsWrite(t, filepath.Join(root, "source.txt"), "initial\n")
	settingsWrite(t, filepath.Join(root, "go.mod"), "module fixture.invalid/range\n\ngo 1.24.0\n")
	settingsWrite(t, filepath.Join(root, "fixture.go"), "package fixture\n")
	cliFixtureGit(t, root, "add", ".")
	cliFixtureGit(t, root, "add", "-f", ".weft/process.yaml")
	cliFixtureGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "chain fixture")
	sourceHead := cliFixtureGit(t, root, "rev-parse", "HEAD")
	// The ad hoc foreground path dispatches through the in-process codex
	// executor, which carries the readiness probe, so the recorder answers
	// `codex login status` without counting it as an engine turn.
	binary, capture := nativecapture.NewNativeCaptureWithReadiness(t, nativecapture.CaptureTempDir+`i=0; while [ "$i" -lt 100000 ]; do i=$((i+1)); done
printf 'stage %s\n' "$n" >> source.txt
git -c user.name=Fixture -c user.email=fixture@example.invalid commit -qam range
printf '%s\n' '{"type":"thread.started","thread_id":"retained-local-session"}' '{"type":"item.completed","item":{"type":"agent_message","text":"fixture output"}}' '{"type":"turn.completed"}'
`, "login", "status")
	binDir := filepath.Dir(binary)
	alias := filepath.Join(binDir, "codex")
	if err := os.Symlink(binary, alias); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if resolved, err := exec.LookPath("codex"); err != nil || resolved != alias {
		t.Fatalf("native fixture lookup=%q, %v; want %q", resolved, err, alias)
	}
	project := disabledResultID(t, disabledCLI(t, root, "projects", "create", "--name", "range chain"))
	task := disabledResultID(t, disabledCLI(t, root, "tasks", "create", "--project-id", project, "--name", "chained work", "--description", "fixture work"))
	child, err := cliartifact.CLIExecutable()
	if err != nil {
		t.Fatal(err)
	}
	dispatchRange := func(token string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, child, "-test.run=^TestDisabledPluginCLIChild$", "--", "--disabled-policy-cli", "tasks", "dispatch", task, "--placement", "adhoc", "--executor", "codex", "--stage-range", token)
		cmd.Dir = root
		output, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(output), "outcome=range_completed") || !strings.Contains(string(output), "result=validated") {
			t.Fatalf("range %s: %v\n%s", token, err, output)
		}
		if strings.Count(string(output), `gate="verification"`) < 1 {
			t.Fatalf("range skipped its fresh gate: %s", output)
		}
		return string(output)
	}
	type snapshot struct{ run, owner, actor, head, base, session string }
	inspect := func(want int) []snapshot {
		t.Helper()
		host, err := sql.Open("sqlite", filepath.Join(root, ".weft", "daemon.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = host.Close() }()
		var live, closed, releases int
		if err = host.QueryRow(`SELECT count(*) FROM adhoc_grants WHERE state NOT IN ` + adhoclease.GrantReleasedStatesSQL()).Scan(&live); err != nil || live != 0 {
			t.Fatal("host lease not released", live, err)
		}
		if err = host.QueryRow(`SELECT count(*) FROM adhoc_task_bindings WHERE phase='closed'`).Scan(&closed); err != nil || closed != want {
			t.Fatal("host binding not closed", closed, err)
		}
		if err = host.QueryRow(`SELECT count(*) FROM adhoc_operations WHERE kind='release' AND state='confirmed'`).Scan(&releases); err != nil || releases != want {
			t.Fatal("host release not acknowledged", releases, err)
		}
		rows, err := host.Query(`SELECT g.run_id,g.owner_id,b.actor_id,json_extract(s.handoff_json,'$.Result.head_commit'),json_extract(s.handoff_json,'$.Result.base_commit'),json_extract(s.state_json,'$.affinity_sessions.alpha.session_id') FROM adhoc_grants g JOIN adhoc_task_bindings b ON b.lease_token=g.lease_token JOIN run_states s ON s.run_id=g.run_id WHERE g.task_ref=? ORDER BY g.granted_at,g.run_id`, task)
		if err != nil {
			t.Fatal(err)
		}
		var result []snapshot
		for rows.Next() {
			var row snapshot
			if err = rows.Scan(&row.run, &row.owner, &row.actor, &row.head, &row.base, &row.session); err != nil {
				t.Fatal(err)
			}
			result = append(result, row)
		}
		if err = errors.Join(rows.Err(), rows.Close()); err != nil {
			t.Fatal(err)
		}
		local, err := sql.Open("sqlite", filepath.Join(root, ".weft", "sdlc.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = local.Close() }()
		var guards, active, ended, completes int
		var lock, claimant string
		if err = local.QueryRow(`SELECT count(*) FROM adhoc_task_guards WHERE task_id=?`, task).Scan(&guards); err != nil || guards != 0 {
			t.Fatal("provider guard retained", guards, err)
		}
		if err = local.QueryRow(`SELECT locked_by,claimed_by FROM tasks WHERE id=?`, task).Scan(&lock, &claimant); err != nil || lock != "" || len(result) != want || claimant != result[0].actor {
			t.Fatal("provider author/lock changed", lock, claimant, err)
		}
		if err = local.QueryRow(`SELECT count(*) FROM work_sessions WHERE task_id=? AND status='active'`, task).Scan(&active); err != nil || active != 0 {
			t.Fatal("audit session active", active, err)
		}
		if err = local.QueryRow(`SELECT count(*) FROM work_sessions WHERE task_id=? AND status='ended'`, task).Scan(&ended); err != nil || ended != want {
			t.Fatal("fresh audit sessions missing", ended, err)
		}
		if err = local.QueryRow(`SELECT count(*) FROM adhoc_task_receipts WHERE task_id=? AND kind='complete'`, task).Scan(&completes); err != nil || completes != 0 {
			t.Fatal("range sent task Complete RPC", completes, err)
		}
		return result
	}
	audit := func(want int) {
		t.Helper()
		raw, err := json.Marshal(disabledCLI(t, root, "tasks", "list_gate_evaluations", "--task-id", task))
		if err != nil {
			t.Fatal(err)
		}
		var page struct {
			Status string                          `json:"status"`
			Rows   []executor.GateEvaluationRecord `json:"gate_evaluations"`
		}
		if err = json.Unmarshal(raw, &page); err != nil {
			t.Fatal(err)
		}
		if page.Status != "ok" || len(page.Rows) != want {
			t.Fatalf("fresh gate audit missing: %s", raw)
		}
		for i, row := range page.Rows {
			from, to, model := "alpha", "checkpoint", "model-a"
			if i == 1 {
				from, to, model = "beta", "omega", "model-b"
			}
			if row.GateName != "verification" || row.Outcome != "passed" || !row.Passed || row.Attempt != 1 || row.FromState != from || row.ToState != to || row.Model != model {
				t.Fatalf("foreign/reused gate verdict: %+v", row)
			}
		}
		if want == 2 && page.Rows[0].EvaluationID == page.Rows[1].EvaluationID {
			t.Fatal("successor reused gate audit identity")
		}
	}
	dispatchRange("alpha..checkpoint")
	audit(1)
	first := inspect(1)[0]
	if first.session != "retained-local-session" {
		t.Fatal("source session not persisted", first.session)
	}
	// An alias cannot substitute for the provider's acknowledged opaque position.
	taskResult := disabledCLI(t, root, "tasks", "get", task)
	raw, err := json.Marshal(taskResult)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(`"status":"done"`)) {
		t.Fatal("first range completed task")
	}
	dispatchRange("checkpoint..omega")
	audit(2)
	records := inspect(2)
	second := records[1]
	if second.run == first.run || second.owner == first.owner || second.actor != first.actor || second.base != first.head || second.session != first.session {
		t.Fatal("successor identity/workspace/affinity mismatch", records)
	}
	layout, err := runtimepath.Current()
	if err != nil {
		t.Fatal(err)
	}
	freshCaches := nativecapture.ManagedCodexCaches(t, capture, 1, layout.Root)
	freshGrantSnapshot := gitfixture.ReadManagedSnapshot(t, root, filepath.Join(capture, "1.git"))
	freshGrantRoots, freshGrantErr := json.Marshal(append(freshGrantSnapshot.LeaseWriteDirectories(), freshCaches.GoBuild, freshCaches.Lint))
	if freshGrantErr != nil {
		t.Fatal(freshGrantErr)
	}
	freshGrant := "sandbox_workspace_write.writable_roots=" + string(freshGrantRoots)
	freshWorkspace := freshGrantSnapshot.Workspace
	freshArgv := nativecapture.NativeArgs(t, capture, 1)
	freshWant := []string{"exec", "-c", `approval_policy="never"`, "-c", `sandbox_mode="workspace-write"`, "-m", "model-a", "-C", freshWorkspace, "-c", `model_reasoning_effort="high"`, "-c", freshGrant}
	freshWant = withCodexLaunchOverrides(t, freshWant, freshCaches)
	if !reflect.DeepEqual(freshArgv, freshWant) {
		t.Fatalf("fresh argv=%q want=%q", freshArgv, freshWant)
	}
	argv := nativecapture.NativeArgs(t, capture, 2)
	resumeCaches := nativecapture.ManagedCodexCaches(t, capture, 2, layout.Root)
	grantSnapshot := gitfixture.ReadManagedSnapshot(t, root, filepath.Join(capture, "2.git"))
	grantRoots, grantErr := json.Marshal(append(grantSnapshot.LeaseWriteDirectories(), resumeCaches.GoBuild, resumeCaches.Lint))
	if grantErr != nil {
		t.Fatal(grantErr)
	}
	grant := "sandbox_workspace_write.writable_roots=" + string(grantRoots)
	want := []string{"exec", "resume", first.session, "-c", `approval_policy="never"`, "-c", `sandbox_mode="workspace-write"`, "-m", "model-b", "-c", `model_reasoning_effort="medium"`, "-c", grant}
	want = withCodexLaunchOverrides(t, want, resumeCaches)
	if !reflect.DeepEqual(argv, want) {
		t.Fatalf("actual plugin successor argv=%q want=%q", argv, want)
	}
	a, err := os.ReadFile(filepath.Join(capture, "1.cwd"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(capture, "2.cwd"))
	if err != nil {
		t.Fatal(err)
	}
	if string(a) == string(b) {
		t.Fatal("successor reused workspace")
	}
	for _, cwd := range []string{strings.TrimSpace(string(a)), strings.TrimSpace(string(b))} {
		// #nosec G703 -- Read-only absence check of CWDs recorded by this test-owned executable in an isolated runtime.
		if _, err = os.Stat(cwd); !os.IsNotExist(err) {
			t.Fatal("disposed workspace retained", cwd, err)
		}
	}
	if got := cliFixtureGit(t, root, "show", second.head+":source.txt"); got != "initial\nstage 1\nstage 2" {
		t.Fatal("successor lost predecessor result", got)
	}
	if cliFixtureGit(t, root, "rev-parse", "HEAD") != sourceHead {
		t.Fatal("source checkout moved")
	}

	t.Run("output_failure", func(t *testing.T) {
		other := disabledResultID(t, disabledCLI(t, root, "tasks", "create", "--project-id", project, "--name", "output failure", "--description", "fixture work"))
		ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, child, "-test.run=^TestTasksDispatchRangeOutputFailureChild$", "--", "--range-output-failure-child", "tasks", "dispatch", other, "--placement", "adhoc", "--executor", "codex", "--stage-range", "alpha..checkpoint")
		cmd.Dir = root
		output, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 2 {
			t.Fatalf("range output refusal exit=%v want 2: %s", err, output)
		}
		for _, text := range []string{"outcome=infrastructure_error exit_code=2", "provider_terminal=confirmed", "fixture range result output refused"} {
			if !strings.Contains(string(output), text) {
				t.Fatalf("missing %q: %s", text, output)
			}
		}
		if strings.Contains(string(output), "outcome=range_completed") {
			t.Fatalf("failed presentation claimed range success: %s", output)
		}
		db, err := sql.Open("sqlite", filepath.Join(root, ".weft", "daemon.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		var settled int
		if err = db.QueryRow(`SELECT count(*) FROM adhoc_grants g JOIN adhoc_task_bindings b ON b.lease_token=g.lease_token JOIN run_states s ON s.run_id=g.run_id WHERE g.task_ref=? AND g.state='revoked' AND b.phase='closed' AND json_extract(s.handoff_json,'$.Phase')='ready'`, other).Scan(&settled); err != nil || settled != 1 {
			t.Fatal("presentation failure erased physical settlement", settled, err)
		}
	})
}

func withCodexLaunchOverrides(t *testing.T, want []string, caches executortest.CodexCachePaths) []string {
	t.Helper()
	binary, err := cliartifact.CLIExecutable()
	if err != nil {
		t.Fatal(err)
	}
	binary, err = filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, executortest.CodexDocsOnlyMCPOverride(t, binary, nil)...)
	want = append(want, caches.OverrideArgs()...)
	return append(want, "--json", "-")
}
