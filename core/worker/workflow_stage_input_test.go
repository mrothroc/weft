package worker

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/process"
)

type handoffFixture struct {
	artifactHookFixture
	body, revision, actor, prompt string
	calls                         int
	readErr                       error
	pin                           string
	tamper                        bool
	noHooks                       bool
	contractErr                   error
}

func (h *handoffFixture) Contract(context.Context) error { return h.contractErr }

func inputFile(name, text string) executor.ArtifactFile {
	return executor.ArtifactFile{Name: name, Content: []byte(text), Digest: fmt.Sprintf("%x", sha256.Sum256([]byte(text)))}
}

func (h *handoffFixture) Invoke(ctx context.Context, r executor.ArtifactRequest) (executor.ArtifactAck, error) {
	if r.Hook.Handler == "opaque" {
		if r.Phase == "publish" {
			h.actor = r.Binding.Actor
			h.body = string(r.Files[0].Content)
			if h.actor == "first" {
				return executor.ArtifactAck{}, executor.ArtifactFailure("ARTIFACT_HOOK_FAILED", nil)
			}
		}
		return h.artifactHookFixture.Invoke(ctx, r)
	}
	a := executor.ArtifactAck{Version: 1, Phase: r.Phase, Binding: r.Binding, OperationKey: r.OperationKey, InputDigest: r.InputDigest, Receipt: "absent-v1"}
	if h.body == "" {
		return a, nil
	}
	body := inputFile("body", h.body)
	a.StoredRef = "ref"
	a.Revision = h.revision
	a.Receipt = body.Digest
	if r.Phase == "read" {
		if h.tamper {
			body.Content = []byte("changed")
		}
		if h.readErr != nil {
			return a, h.readErr
		}
		a.Files = []executor.ArtifactFile{inputFile("instruction", "Implement the approved input below."), body}
	}
	return a, nil
}

func (h *handoffFixture) Execute(_ context.Context, l executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	h.calls++
	h.prompt = defaultPromptContextExtractor{}.Extract(l.TaskSpec).Description
	if strings.Contains(h.prompt, "Write these declared") {
		return gate.StageOutput{}, os.WriteFile(filepath.Join(ws.RootDir, ".weft/artifacts/output.md"), []byte(l.Run.RunID+" exact bytes\n"), 0600)
	}
	if strings.Contains(string(l.TaskSpec), "obsolete") {
		return gate.StageOutput{}, errors.New("obsolete context leaked")
	}
	return gate.StageOutput{Data: "ok"}, nil
}

func (h *handoffFixture) run(t *testing.T, placement, actor, start string) error {
	t.Helper()
	h.calls = 0
	raw := `process: {name: opaque}
initial: compose
states:
 - name: compose
   executor_action: compose
   outputs: [{name: opaque, path: .weft/artifacts/output.md}]
   artifact_hook: {version: 1, handler: opaque}
 - {name: apply, executor_action: apply}
 - {name: omega, terminal: true, terminal_kind: success}
transitions:
 - {from: compose, to: [omega, apply]}
 - {from: apply, to: [omega]}
`
	spec := json.RawMessage(`{"task":{"title":"opaque","description":"Only write the old output"},"context":{"extra":{"weft.stage_input.v1":{"stage":"apply","action":"apply","source_handler":"opaque","superseded_extra_key":"owner.old"},"owner.old":"obsolete"}}}`)
	if h.pin != "" {
		spec = []byte(strings.Replace(string(spec), `"stage":"apply"`, `"stored_ref":"ref","revision":"`+h.pin+`","stage":"apply"`, 1))
	}
	run := executor.RunBinding{RunID: actor, Attempt: 1, DispatchedAt: time.Now().UTC(), Placement: placement, Lease: executor.LeaseRef{Token: "token", Generation: "generation"}}
	lease := &executor.TaskLease{Run: run, TaskID: "task", TaskSpec: spec, ExecutionID: "executor", LeaseToken: "token", LeaseGeneration: "generation", RequiredEngine: "fixture", Workflow: &executor.WorkflowSpec{ProcessYAML: raw, StartState: start}, Contract: executor.TaskContract{ExecutionSettingsVersion: 1, ExecutorDefaults: executor.ExecutionSettingsSnapshot{"fixture": {Adapter: "fixture"}}}}
	w := NewWorkflowRunner(&wfMockBackend{}, func(string) (executor.RuntimeEngine, error) { return h, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, nil)
	w.executionSettingsVersion = 1
	w.runStates = &artifactRunState{c: executor.RunStateContext{Run: run, ExecutionID: "executor", AuthorRef: actor, Subject: executor.RunStateSubject{TaskRef: "task"}, Workflow: executor.RunStateWorkflow{SHA256: "sha"}}}
	if !h.noHooks {
		w.artifactHooks = h
	}
	return w.RunWorkflow(t.Context(), lease)
}

func TestFreshRunWithoutArtifactHooksSkipsAbsentStageInput(t *testing.T) {
	for name, h := range map[string]*handoffFixture{
		"missing":    {noHooks: true},
		"undeclared": {contractErr: executor.ArtifactFailure("ARTIFACT_HOOK_UNAVAILABLE", nil)},
	} {
		t.Run(name, func(t *testing.T) {
			err := h.run(t, "adhoc", "fresh", "apply")
			if err != nil || h.calls != 1 || strings.Contains(h.prompt, "## Stage input") {
				t.Errorf("calls=%d err=%v prompt=%q", h.calls, err, h.prompt)
			}
			h.pin = "v1"
			h.refuses(t, "ARTIFACT_HOOK_UNAVAILABLE")
		})
	}
}

func TestStageInputRefusesFailedContractProbe(t *testing.T) {
	h := &handoffFixture{contractErr: executor.ArtifactFailure("ARTIFACT_HOOK_UNAVAILABLE", errors.New("transport failed"))}
	h.refuses(t, "ARTIFACT_HOOK_UNAVAILABLE")
}

func TestRunHandoffRerunAfterFailedDesignImplementsApprovedDesign(t *testing.T) {
	for _, p := range []string{"pool", "adhoc"} {
		t.Run(p, func(t *testing.T) {
			h := new(handoffFixture)
			if err := h.run(t, p, "first", "compose"); err == nil || h.actor != "first" {
				t.Fatalf("first publication %v %q", err, h.actor)
			}
			if err := h.run(t, p, "second", "compose"); err != nil || h.actor != "second" {
				t.Fatalf("replacement %v %q", err, h.actor)
			}
			h.revision = "approved-2"
			h.pin = h.revision
			err := h.run(t, p, "third", "apply")
			if err != nil || h.calls != 1 || !strings.Contains(h.prompt, "Implement the approved input") || !strings.Contains(h.prompt, h.revision) || !strings.Contains(h.prompt, "second exact bytes\n") || strings.Contains(h.prompt, "first exact") {
				t.Fatalf("handoff calls=%d err=%v prompt=%s", h.calls, err, h.prompt)
			}
		})
	}
}
func TestImplementationRunRefusesOversizedApprovedDesign(t *testing.T) {
	h := &handoffFixture{body: strings.Repeat("x", executor.MaxArtifactBytes+1), revision: "v2"}
	h.refuses(t, "ARTIFACT_TOO_LARGE")
}
func (h *handoffFixture) refuses(t *testing.T, reason string) {
	t.Helper()
	err := h.run(t, "pool", "third", "apply")
	var failure *executor.ArtifactError
	if h.calls != 0 || !errors.As(err, &failure) || failure.Reason != reason {
		t.Fatalf("calls=%d error=%v", h.calls, err)
	}
}
func TestStageInputBoundary(t *testing.T) {
	h := new(handoffFixture)
	if err := h.run(t, "adhoc", "third", "apply"); err != nil || h.calls != 1 || strings.Contains(h.prompt, "approved input") {
		t.Fatal(err, h.prompt)
	}
	h.body = strings.Repeat("é", executor.MaxArtifactBytes/2)
	h.revision = "v2"
	if err := h.run(t, "pool", "third", "apply"); err != nil || !strings.Contains(h.prompt, h.body) {
		t.Fatal("boundary", err)
	}
	h.readErr = executor.ArtifactFailure("ARTIFACT_READ_FAILED", nil)
	h.refuses(t, "ARTIFACT_READ_FAILED")
	h.readErr = nil
	h.tamper = true
	h.refuses(t, "ARTIFACT_MALFORMED")
	h.tamper = false
	h.pin = "v1"
	h.refuses(t, "ARTIFACT_REVISION_CONFLICT")
	h.body = ""
	h.refuses(t, "ARTIFACT_REVISION_CONFLICT")
}

func TestStageInputOnlyOnFreshStage(t *testing.T) {
	s := &stageInput{StageInput: executor.StageInput{Stage: "apply", Action: "apply", SourceHandler: "source"}}
	def := &process.ProcessDefinition{States: map[string]process.State{"author": {ArtifactHook: &process.ArtifactHook{Handler: "source"}, Outputs: []process.OutputArtifact{{Name: "out"}}}}}
	state := process.State{Name: "apply", ExecutorAction: "apply"}
	if !s.matches(def, state) {
		t.Fatal("fresh entry missed")
	}
	for _, execution := range []*process.ExecutionSettings{{SessionAffinity: "author"}, {IndependentOf: "author"}} {
		state.Execution = execution
		if s.matches(def, state) {
			t.Fatal("input must not override a bound session or independent review")
		}
	}
	state.Execution = nil
	delete(def.States, "author")
	if s.matches(def, state) {
		t.Fatal("unrelated workflow matched")
	}
}
