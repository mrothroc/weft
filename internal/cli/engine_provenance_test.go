//go:build darwin || linux

package cli

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/mcp"

	_ "modernc.org/sqlite"
)

// engineProvenanceLine is the exact single text line the ad hoc text renderer
// emits, without the opaque run id.
func engineProvenanceLine(executor, adapter, provider, model string) string {
	return fmt.Sprintf("executor=%q adapter=%q provider=%q model=%q", executor, adapter, provider, model)
}

// engineProvenanceOutcome projects only the fields under test, so the test
// compiles against a checkout that has not yet learned the field and fails
// behaviourally (missing JSON object) rather than at compile time.
type engineProvenanceOutcome struct {
	RunID  string `json:"run_id"`
	Result *struct {
		RefName    string `json:"ref_name"`
		HeadCommit string `json:"head_commit"`
	} `json:"result_reference"`
	EngineProvenance *struct {
		RunID    string `json:"run_id"`
		Executor string `json:"executor"`
		Adapter  string `json:"adapter"`
		Provider string `json:"provider"`
		Model    string `json:"model"`
	} `json:"engine_provenance"`
}

type engineProvenanceRunState struct {
	EngineProvenance *struct {
		RunID    string `json:"run_id"`
		Executor string `json:"executor"`
		Adapter  string `json:"adapter"`
		Provider string `json:"provider"`
		Model    string `json:"model"`
	} `json:"engine_provenance"`
}

// engineProvenanceFixture is cliWorkflowFixture with a v1 execution contract,
// which both forces the run-state writer and lets the executor's configured
// default model stand in when --model is omitted.
func engineProvenanceFixture(t *testing.T, defaultModel string) (string, mcp.DaemonToolDeps, *bytes.Buffer) {
	t.Helper()
	root, _, _, a, deps := cliWorkflowFixture(t)
	a.ExecutionSettingsVersion = coreexecutor.ExecutionSettingsVersion
	deps.DispatchConfigSource = func() (mcp.DispatchConfigSnapshot, error) {
		return mcp.DispatchConfigSnapshot{ExecutorDefaults: coreexecutor.ExecutionSettingsSnapshot{
			"fixture": {Adapter: "pi", Model: defaultModel, Options: map[string]string{"effort": "high"}},
		}}, nil
	}
	out, ok := tasksDispatchCmd.OutOrStdout().(*bytes.Buffer)
	if !ok {
		t.Fatalf("dispatch output is %T, want a bytes buffer", tasksDispatchCmd.OutOrStdout())
	}
	return root, deps, out
}

func runEngineProvenanceDispatch(t *testing.T, root, format, model string) {
	t.Helper()
	args := []string{"--prompt", "fixture provenance work", "--placement", "adhoc", "--executor", "fixture", "--root", root, "--output-format", format}
	if model != "" {
		args = append(args, "--model", model)
	}
	tasksDispatchCmd.SetArgs(args)
	if err := tasksDispatchCmd.Execute(); err != nil {
		t.Fatalf("dispatch exited: %v", err)
	}
}

// assertRunStateProvenance reads the run's state_json and asserts the engine
// provenance object recorded at init, including the run id it carries.
func assertRunStateProvenance(t *testing.T, root, runID, executor, adapter, provider, model string) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	var raw []byte
	if err := db.QueryRow(`SELECT state_json FROM run_states WHERE run_id=?`, runID).Scan(&raw); err != nil {
		t.Fatalf("run state row for %q: %v", runID, err)
	}
	var state engineProvenanceRunState
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	if state.EngineProvenance == nil {
		t.Fatalf("run state records no engine_provenance: %s", raw)
	}
	p := state.EngineProvenance
	if p.RunID != runID || p.Executor != executor || p.Adapter != adapter || p.Provider != provider || p.Model != model {
		t.Fatalf("run state engine_provenance=%+v, want run=%q executor=%q adapter=%q provider=%q model=%q", *p, runID, executor, adapter, provider, model)
	}
}

func TestCLIAdhocEngineProvenanceTextAndJSON(t *testing.T) {
	const explicitModel = "openrouter/deepseek/deepseek-v4.1-flash:nitro"
	for _, tc := range []struct {
		name, format, model, provider string
	}{
		{"text", "text", explicitModel, "openrouter"},
		{"json", "json", explicitModel, "openrouter"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, deps, out := engineProvenanceFixture(t, "anthropic/claude-sonnet-4")
			installCLIFixtureTool(t, deps)
			runEngineProvenanceDispatch(t, root, tc.format, tc.model)
			text := out.String()

			if tc.format == "text" {
				p := engineProvenanceLine("fixture", "pi", tc.provider, tc.model)
				lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
				var provenance, run string
				for _, line := range lines {
					switch {
					case strings.HasPrefix(line, "engine_provenance "):
						if provenance != "" {
							t.Fatalf("more than one engine_provenance line:\n%s", text)
						}
						provenance = line
					case strings.HasPrefix(line, "outcome="):
						if i := strings.Index(line, `run="`); i >= 0 {
							run = line[i+len(`run="`):]
							run = run[:strings.Index(run, `"`)]
						}
					}
				}
				if provenance == "" {
					t.Fatalf("text output has no engine_provenance line:\n%s", text)
				}
				if !strings.HasSuffix(provenance, p) || !strings.Contains(provenance, `run="`) {
					t.Fatalf("engine_provenance line %q, want run and %q", provenance, p)
				}
				if run == "" || !strings.Contains(provenance, fmt.Sprintf("run=%q", run)) {
					t.Fatalf("engine_provenance run id does not match outcome run %q: %q", run, provenance)
				}
				assertRetainedHead(t, root, text)
				assertRunStateProvenance(t, root, run, "fixture", "pi", tc.provider, tc.model)
				return
			}

			var outcome engineProvenanceOutcome
			if err := json.Unmarshal([]byte(text), &outcome); err != nil {
				t.Fatalf("stdout is not one JSON object: %v\n%s", err, text)
			}
			if outcome.EngineProvenance == nil {
				t.Fatalf("JSON outcome has no engine_provenance object:\n%s", text)
			}
			p := outcome.EngineProvenance
			if p.RunID != outcome.RunID || p.Executor != "fixture" || p.Adapter != "pi" || p.Provider != tc.provider || p.Model != tc.model {
				t.Fatalf("JSON engine_provenance=%+v, want run=%q fixture/pi %s/%s", *p, outcome.RunID, tc.provider, tc.model)
			}
			if outcome.Result == nil || outcome.Result.RefName == "" {
				t.Fatalf("no retained result: %s", text)
			}
			if got := cliFixtureGit(t, root, "rev-parse", outcome.Result.RefName); got != outcome.Result.HeadCommit {
				t.Fatalf("retained head %s is not the verified head %s", outcome.Result.HeadCommit, got)
			}
			assertRunStateProvenance(t, root, outcome.RunID, "fixture", "pi", tc.provider, tc.model)
		})
	}
}

// TestCLIAdhocEngineProvenanceExecutorDefaultModel proves the effective model
// is the executor's configured default when --model is omitted, not an empty
// string and not the adapter name.
func TestCLIAdhocEngineProvenanceExecutorDefaultModel(t *testing.T) {
	const defaultModel = "anthropic/claude-sonnet-4"
	root, deps, out := engineProvenanceFixture(t, defaultModel)
	installCLIFixtureTool(t, deps)
	runEngineProvenanceDispatch(t, root, "text", "")
	text := out.String()
	want := engineProvenanceLine("fixture", "pi", "anthropic", defaultModel)
	if !strings.Contains(text, "engine_provenance ") || !strings.Contains(text, want) {
		t.Fatalf("executor default model not the effective provenance:\n%s", text)
	}
	var run string
	for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		if strings.HasPrefix(line, "outcome=") {
			if i := strings.Index(line, `run="`); i >= 0 {
				run = line[i+len(`run="`):]
				run = run[:strings.Index(run, `"`)]
			}
		}
	}
	if run == "" {
		t.Fatalf("no run id in text output:\n%s", text)
	}
	assertRunStateProvenance(t, root, run, "fixture", "pi", "anthropic", defaultModel)
}

// assertRetainedHead extracts the validated result line and proves the verified
// result branch still points at the recorded head: no commit is rewritten or
// amended after verification.
func assertRetainedHead(t *testing.T, root, text string) {
	t.Helper()
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, "result=validated ") {
			continue
		}
		var repo, ref, base, head string
		if _, err := fmt.Sscanf(line, "result=validated repository=%q ref=%q base=%q head=%q", &repo, &ref, &base, &head); err != nil {
			t.Fatalf("result line: %v: %q", err, line)
		}
		if got := cliFixtureGit(t, root, "rev-parse", ref); got != head {
			t.Fatalf("retained branch %s head %s != verified head %s", ref, got, head)
		}
		return
	}
	t.Fatalf("no validated result line:\n%s", text)
}
