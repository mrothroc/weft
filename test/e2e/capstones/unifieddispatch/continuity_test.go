//go:build darwin || linux

package unifieddispatch

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func orchestrationFixture(t *testing.T, stock bool) *e2eutil.PublicationFixture {
	t.Helper()
	text := e2eutil.OrchestrationWorkflow
	if stock {
		raw, err := os.ReadFile(filepath.Join(e2eutil.FindRepoRoot(), "sdlc-contract", "workflows", "software-engineering.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		text = string(raw)
	}
	config := "max_concurrent: 1\ndefault_executor: codex\nexecution_timeout: 30s\nworker: {poll_interval: 25ms, backoff_max: 50ms}\n" + e2eutil.OrchestrationDaemonConfig
	witness := t.TempDir()
	engines := unavailableFixtureEngines()
	for name, script := range map[string]string{"codex": e2eutil.OrchestrationAuthorEngine, "pi": e2eutil.OrchestrationReviewerEngine} {
		if name == "pi" {
			script = strings.Replace(script, `cat > "$m.prompt"`, `cat > "$m.prompt"
if [ ! -s "$m.prompt" ]; then
  found=""
  for arg in "$@"; do
    if [ -n "$found" ]; then printf '%s\n' "$arg" >> "$m.prompt"; fi
    if [ "$arg" = -- ]; then found=yes; fi
  done
fi`, 1)
		}
		engines[name] = strings.ReplaceAll(script, "ENGINE", name)
	}
	f := e2eutil.NewPublicationWorkspaceWithEngines(t, true, text, "", config, engines, "AO_WITNESS="+witness, "GOWORK=off", "GOPROXY=off", "GOSUMDB=off")
	assertFixtureEnginePaths(t, f, "codex", "pi", "claude", "opencode")
	for name, data := range e2eutil.TwoStateFixtureFiles() {
		e2eutil.WritePublicationFixture(t, filepath.Join(f.Env.Root, name), data, 0600)
	}
	f.Git("add", "go.mod", "answer.go", "answer_test.go")
	f.Git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "buildable orchestration fixture")
	return f
}
func poolContinuity(t *testing.T) {
	f := orchestrationFixture(t, false)
	task := e2eutil.StringField(t, e2eutil.ToolObject(t, f.Env.MCP.CallTool("tasks", map[string]any{"action": "create", "project_id": f.Project, "name": "pool session affinity", "description": "Design, independently review, and implement the fixture result.", "acceptance_criteria": "ao-result.txt records the orchestration result"})), "id")
	epoch := e2eutil.StartWorkerConcurrencyEpoch(t, e2eutil.PublicationBinary(), f.Env, "affinity", false, f.ChildEnv...)
	if out, err := f.CLI("tasks", "dispatch", task, "--placement", "pool", "--executor", "codex", "--model", "ao-design-model", "--root", f.Env.Root); err != nil {
		t.Fatalf("pool settings/artifact admission: %v\n%s", err, out)
	}
	resumeChecked := false
	e2eutil.WorkerConcurrencyWait(t, "pool artifact/session workflow did not complete", func() bool {
		var status string
		err := f.Env.DB.QueryRow("SELECT status FROM task_queue WHERE task_id=?", task).Scan(&status)
		if err != nil && err != sql.ErrNoRows {
			t.Fatal(err)
		}
		if status == "failed" {
			prompt, _ := os.ReadFile(filepath.Join(fixtureEnvironmentValue(t, f.ChildEnv, "AO_WITNESS"), "pi-001.prompt"))
			t.Fatalf("pool artifact workflow failed; actual reviewer input: %s", prompt)
		}
		if !resumeChecked {
			meta, err := os.ReadFile(filepath.Join(fixtureEnvironmentValue(t, f.ChildEnv, "AO_WITNESS"), "codex-002.meta"))
			if err == nil && strings.Contains(string(meta), "\nsession=") && strings.HasSuffix(string(meta), "\n") {
				assertPoolResume(t, f, readPoolState(t, f, task))
				resumeChecked = true
			}
		}
		return status == "completed"
	})
	epoch.Stop()
	stderr, err := os.ReadFile(epoch.Stderr)
	if err != nil {
		t.Fatal(err)
	}
	for _, refusal := range []string{"EXECUTION_PLACEMENT_UNSUPPORTED", "artifact_stage_unsupported"} {
		if strings.Contains(string(stderr), refusal) {
			t.Fatalf("pool refused continuity: %s", stderr)
		}
	}
	state := readPoolState(t, f, task)
	assertPoolResume(t, f, state)
	visits := map[string]string{}
	for _, visit := range state.StageVisits {
		if visit.Status == "complete" {
			visits[visit.Stage] = visit.SelectedEngine
		}
	}
	for stage, engine := range map[string]string{"needs_design": "codex", "design_ready": "pi", "implement_design": "codex"} {
		if visits[stage] != engine {
			t.Errorf("persisted completed visit %s=%s want=%s", stage, visits[stage], engine)
		}
	}
}
func readPoolState(t *testing.T, f *e2eutil.PublicationFixture, task string) executor.RunState {
	t.Helper()
	var runID string
	if err := f.Env.DB.QueryRow("SELECT run_id FROM task_queue WHERE task_id=?", task).Scan(&runID); err != nil {
		t.Fatal(err)
	}
	// Each call reopens the durable owner; this is never the runner's session map.
	db := e2eutil.OpenCapstoneDBReadOnly(t, filepath.Join(f.Env.Root, ".weft", "daemon.db"))
	var raw []byte
	if err := db.QueryRow("SELECT state_json FROM run_states WHERE run_id=?", runID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var state executor.RunState
	if err := json.Unmarshal(raw, &state); err != nil || state.RunID != runID {
		t.Fatalf("reopened exact run-state: run=%s err=%v", runID, err)
	}
	return state
}
func assertPoolResume(t *testing.T, f *e2eutil.PublicationFixture, state executor.RunState) {
	t.Helper()
	author, exists := state.AffinitySessions["needs_design"]
	if !exists || author.Engine != "codex" || author.SessionID == "" {
		t.Fatal("reopened run-state lost author session")
	}
	witness := fixtureEnvironmentValue(t, f.ChildEnv, "AO_WITNESS")
	first, err := os.ReadFile(filepath.Join(witness, "codex-001.meta"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile(filepath.Join(witness, "codex-002.argv"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(first), "session="+author.SessionID+"\n") || !strings.Contains(string(second), "resume\n"+author.SessionID+"\n") {
		t.Fatalf("pool did not resume recorded earlier session %q: first=%s resumed argv=%s", author.SessionID, first, second)
	}
	reviewer, err := os.ReadFile(filepath.Join(witness, "pi-001.meta"))
	if err != nil || strings.Contains(string(reviewer), "session="+author.SessionID+"\n") {
		t.Fatalf("independent reviewer reused author session: %s %v", reviewer, err)
	}

}

func stockCorridor(t *testing.T) {
	f := orchestrationFixture(t, true)
	raw, err := os.ReadFile(filepath.Join(e2eutil.FindRepoRoot(), "sdlc-contract", "workflows", "software-engineering.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	def, err := process.ParseProcessYAML(raw)
	if err != nil {
		t.Fatal(err)
	}
	corridor, err := process.ForwardCorridor(def, "needs_design", "ready_for_implementation")
	if err != nil {
		t.Fatalf("stock corridor resolution: %v", err)
	}
	if strings.Join(corridor, ",") != "needs_design,design_ready,ready_for_implementation" {
		t.Fatalf("stock corridor=%+v", corridor)
	}
	f.Git("rm", "--", ".weft/process.yaml")
	f.Git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "select served stock workflow")
	if out, err := f.CLI("projects", "update", "--project-id", f.Project, "--process-name", "software-engineering"); err != nil {
		t.Fatalf("stock selection %v %s", err, out)
	}
	task := e2eutil.StringField(t, e2eutil.ToolObject(t, f.Env.MCP.CallTool("tasks", map[string]any{"action": "create", "project_id": f.Project, "name": "stock design corridor", "description": "Design and independently review the fixture.", "acceptance_criteria": "The stored design is independently approved."})), "id")
	if out, err := f.CLI("tasks", "update", "--task-id", task, "--status", "needs_design"); err != nil {
		t.Fatalf("stock entry %v %s", err, out)
	}
	author := strings.TrimPrefix(e2eutil.OrchestrationAuthorEngine, e2eutil.OrchestrationWitnessPrologue)
	review := strings.TrimPrefix(e2eutil.OrchestrationReviewerEngine, e2eutil.OrchestrationWitnessPrologue)
	review = strings.Replace(review, `printf 'ao review complete\n'`, `:`, 1)
	review = "{\n" + review + "\n} >/dev/null\n"
	review += "thread=\"stock-review-session\"\nmessage=\"review complete\"\n" + e2eutil.NativeCodexStream("message", "thread") + "\n"
	script := e2eutil.OrchestrationWitnessPrologue + `if grep -q 'Stored artifact review input' "$m.prompt"; then
` + review + "\nelse\n" + author + "\nfi\n"
	executortest.WriteFakeEngine(t, filepath.Join(f.Env.Root, "bin", "codex"), executortest.WithReadinessArgv(strings.ReplaceAll(script, "ENGINE", "codex"), "login", "status"))
	out, err := f.CLI("tasks", "dispatch", task, "--placement", "adhoc", "--executor", "codex", "--model", "ao-design-model", "--stage-range", "needs_design..ready_for_implementation", "--root", f.Env.Root)
	if err != nil || strings.Contains(string(out), "RANGE_AMBIGUOUS") || strings.Count(string(out), "outcome=range_completed") != 1 {
		t.Fatalf("stock ranged dispatch: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(fixtureEnvironmentValue(t, f.ChildEnv, "AO_WITNESS"), "codex-003.argv")); !os.IsNotExist(err) {
		t.Fatal("stock range executed implementation beyond arrival")
	}
}
