//go:build darwin || linux

package foregroundtest

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/mcp"

	"wefthq.dev/weft/internal/testutil/clifixture"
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
			if got := clifixture.Git(t, root, "rev-parse", outcome.Result.RefName); got != outcome.Result.HeadCommit {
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
		if got := clifixture.Git(t, root, "rev-parse", ref); got != head {
			t.Fatalf("retained branch %s head %s != verified head %s", ref, got, head)
		}
		return
	}
	t.Fatalf("no validated result line:\n%s", text)
}

type stageProvenanceEntry struct {
	Stage  string `json:"stage"`
	Engine string `json:"engine"`
	Model  string `json:"model"`
	Source string `json:"source"`
}

type stageProvenanceOutcome struct {
	RunID            string                 `json:"run_id"`
	EngineProvenance *engineProvenanceValue `json:"engine_provenance"`
	StageProvenance  []stageProvenanceEntry `json:"stage_provenance"`
}

type engineProvenanceValue struct {
	RunID    string `json:"run_id"`
	Executor string `json:"executor"`
	Adapter  string `json:"adapter"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

func rewriteProvenanceWorkflow(t *testing.T, root, workflow string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte(workflow), 0600); err != nil {
		t.Fatal(err)
	}
	clifixture.Git(t, root, "add", ".weft/process.yaml")
	clifixture.Git(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "stage settings")
}

func addProvenanceLocalOverride(t *testing.T, root, stageModel string) {
	t.Helper()
	ignore := filepath.Join(root, ".gitignore")
	raw, err := os.ReadFile(ignore)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ignore, append(raw, []byte(".weft/execution.local.yaml\n")...), 0600); err != nil {
		t.Fatal(err)
	}
	clifixture.Git(t, root, "add", ".gitignore")
	clifixture.Git(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "ignore local execution")
	if err := os.WriteFile(filepath.Join(root, ".weft", "execution.local.yaml"), []byte("stages:\n  first:\n    model: \""+stageModel+"\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

func parseStageProvenanceText(t *testing.T, text string) []stageProvenanceEntry {
	t.Helper()
	var entries []stageProvenanceEntry
	for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		if !strings.HasPrefix(line, "stage_provenance ") {
			continue
		}
		var entry stageProvenanceEntry
		if _, err := fmt.Sscanf(line, `stage_provenance stage=%q engine=%q model=%q source=%q`, &entry.Stage, &entry.Engine, &entry.Model, &entry.Source); err != nil {
			t.Fatalf("stage_provenance line: %v: %q", err, line)
		}
		entries = append(entries, entry)
	}
	return entries
}

func assertStageProvenance(t *testing.T, got, want []stageProvenanceEntry) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("stage_provenance=%+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("stage_provenance[%d]=%+v, want %+v", i, got[i], want[i])
		}
	}
}

// TestAdhocEngineProvenanceReportsEffectiveStageModel proves an ad hoc result
// names each executed stage's effective engine and model and where it came
// from, in both text and JSON, including a stage model that differs from
// --model and the no-stage-setting control where every stage inherits --model.
func TestAdhocEngineProvenanceReportsEffectiveStageModel(t *testing.T) {
	const (
		runModel   = "openrouter/deepseek/deepseek-v4.1-flash-1214"
		stageModel = "openrouter/deepseek/deepseek-v4.1-flash-1214:nitro"
	)
	for _, tc := range []struct {
		name   string
		format string
		setup  func(t *testing.T, root string)
		want   []stageProvenanceEntry
	}{
		{
			name: "stage-setting/text", format: "text",
			setup: func(t *testing.T, root string) {
				rewriteProvenanceWorkflow(t, root, strings.Replace(clifixture.Workflow,
					" - {name: first, executor_action: implement}",
					" - {name: first, executor_action: implement, execution: {model: \""+stageModel+"\"}}", 1))
			},
			want: []stageProvenanceEntry{
				{Stage: "first", Engine: "fixture", Model: stageModel, Source: "stage"},
				{Stage: "second", Engine: "fixture", Model: runModel, Source: "--model"},
			},
		},
		{
			name: "stage-setting/json", format: "json",
			setup: func(t *testing.T, root string) {
				rewriteProvenanceWorkflow(t, root, strings.Replace(clifixture.Workflow,
					" - {name: first, executor_action: implement}",
					" - {name: first, executor_action: implement, execution: {model: \""+stageModel+"\"}}", 1))
			},
			want: []stageProvenanceEntry{
				{Stage: "first", Engine: "fixture", Model: stageModel, Source: "stage"},
				{Stage: "second", Engine: "fixture", Model: runModel, Source: "--model"},
			},
		},
		{
			name: "local-override/json", format: "json",
			setup: func(t *testing.T, root string) {
				addProvenanceLocalOverride(t, root, stageModel)
			},
			want: []stageProvenanceEntry{
				{Stage: "first", Engine: "fixture", Model: stageModel, Source: ".weft/execution.local.yaml"},
				{Stage: "second", Engine: "fixture", Model: runModel, Source: "--model"},
			},
		},
		{
			name: "control/text", format: "text",
			setup: func(*testing.T, string) {},
			want: []stageProvenanceEntry{
				{Stage: "first", Engine: "fixture", Model: runModel, Source: "--model"},
				{Stage: "second", Engine: "fixture", Model: runModel, Source: "--model"},
			},
		},
		{
			name: "control/json", format: "json",
			setup: func(*testing.T, string) {},
			want: []stageProvenanceEntry{
				{Stage: "first", Engine: "fixture", Model: runModel, Source: "--model"},
				{Stage: "second", Engine: "fixture", Model: runModel, Source: "--model"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, deps, out := engineProvenanceFixture(t, "anthropic/claude-sonnet-4")
			installCLIFixtureTool(t, deps)
			tc.setup(t, root)
			runEngineProvenanceDispatch(t, root, tc.format, runModel)
			text := out.String()
			if tc.format == "text" {
				assertStageProvenance(t, parseStageProvenanceText(t, text), tc.want)
				return
			}
			var outcome stageProvenanceOutcome
			if err := json.Unmarshal([]byte(text), &outcome); err != nil {
				t.Fatalf("stdout is not one JSON object: %v\n%s", err, text)
			}
			assertStageProvenance(t, outcome.StageProvenance, tc.want)
		})
	}
}

// TestAdhocResultKeepsRunDefaultEngineProvenance pins the existing
// engine_provenance field as the run default (dispatch executor and --model)
// even when an executed stage resolves a different model. The field keeps its
// JSON name, object type and run-state value; per-stage settings live only in
// the added stage_provenance entries.
func TestAdhocResultKeepsRunDefaultEngineProvenance(t *testing.T) {
	const (
		runModel   = "openrouter/deepseek/deepseek-v4.1-flash-1214"
		stageModel = "openrouter/deepseek/deepseek-v4.1-flash-1214:nitro"
	)
	for _, format := range []string{"text", "json"} {
		t.Run(format, func(t *testing.T) {
			root, deps, out := engineProvenanceFixture(t, "anthropic/claude-sonnet-4")
			installCLIFixtureTool(t, deps)
			rewriteProvenanceWorkflow(t, root, strings.Replace(clifixture.Workflow,
				" - {name: first, executor_action: implement}",
				" - {name: first, executor_action: implement, execution: {model: \""+stageModel+"\"}}", 1))
			runEngineProvenanceDispatch(t, root, format, runModel)
			text := out.String()
			if format == "text" {
				want := engineProvenanceLine("fixture", "pi", "openrouter", runModel)
				var provenance, run string
				for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
					switch {
					case strings.HasPrefix(line, "engine_provenance "):
						provenance = line
					case strings.HasPrefix(line, "outcome="):
						if i := strings.Index(line, `run="`); i >= 0 {
							run = line[i+len(`run="`):]
							run = run[:strings.Index(run, `"`)]
						}
					}
				}
				if provenance == "" || !strings.HasSuffix(provenance, want) {
					t.Fatalf("engine_provenance=%q, want run-default %q", provenance, want)
				}
				assertRunStateProvenance(t, root, run, "fixture", "pi", "openrouter", runModel)
				return
			}
			var outcome stageProvenanceOutcome
			if err := json.Unmarshal([]byte(text), &outcome); err != nil {
				t.Fatalf("stdout is not one JSON object: %v\n%s", err, text)
			}
			p := outcome.EngineProvenance
			if p == nil {
				t.Fatalf("JSON outcome lost engine_provenance: %s", text)
			}
			if p.RunID != outcome.RunID || p.Executor != "fixture" || p.Adapter != "pi" || p.Provider != "openrouter" || p.Model != runModel {
				t.Fatalf("JSON engine_provenance=%+v, want run default %q", *p, runModel)
			}
			assertRunStateProvenance(t, root, outcome.RunID, "fixture", "pi", "openrouter", runModel)
		})
	}
}
