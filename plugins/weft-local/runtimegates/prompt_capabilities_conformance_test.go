package runtimegates_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/process"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/executor/cliexec"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/plugins/weft-local/workflow"
	"wefthq.dev/weft/plugins/weft-local/workflows"
	"wefthq.dev/weft/sdlc-contract"
	"wefthq.dev/weft/sdlc-contract/workflowprompt"
)

type promptTestT struct{ *testing.T }

func (t promptTestT) Run(id string, f func(workflowprompt.ConformanceT)) bool {
	return t.T.Run(id, func(st *testing.T) { f(promptTestT{st}) })
}

type promptRuntimeAdapter struct{}

func (promptRuntimeAdapter) Observe(ct workflowprompt.ConformanceT, s workflowprompt.Scenario) workflowprompt.Observation {
	t := ct.(promptTestT).T
	if s.Mode == "redispatch" {
		a := capturePromptRun(t, s, "first")
		b := capturePromptRun(t, s, "second")
		a.Instructions = append(a.Instructions, b.Instructions...)
		return a
	}
	return capturePromptRun(t, s, "initial")
}

// Scenario offers are intersected with the real local manifest. Removing a
// shipping declaration cannot be repaired by a fixture offer.
type promptCapabilityExtractor struct {
	coreworker.PromptContextExtractor
	capabilities map[string][]string
}

func (e *promptCapabilityExtractor) ObservePromptCapabilities(context.Context, []string) (map[string][]string, func(context.Context) error, error) {
	return e.capabilities, func(context.Context) error { return nil }, nil
}

type promptCapabilityGates struct {
	capabilities map[string][]string
	mode         string
	rejected     bool
}

func (g *promptCapabilityGates) ObserveGatePromptCapabilities(context.Context, []string) (map[string][]string, func(context.Context) error, error) {
	return g.capabilities, func(context.Context) error { return nil }, nil
}
func (g *promptCapabilityGates) RunGates(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
	if !g.rejected && ((g.mode == "retry") || (g.mode == "auto-rewind" && names[0] == "post_inspect")) {
		g.rejected = true
		return &gate.RunResult{Accepted: false, Violations: []gate.Violation{{Type: "AUTO_FIX", Severity: "HIGH", Description: "Inspect the same assigned widget again."}}}, nil
	}
	r := &gate.RunResult{Accepted: true}
	for _, name := range names {
		r.Results = append(r.Results, gate.GateResult{GateName: name, Passed: true})
	}
	return r, nil
}

type promptCaptureEngine struct {
	t            *testing.T
	instructions []string
	taskID       string
	managed      bool
}

func (e *promptCaptureEngine) Execute(_ context.Context, lease executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	managed := ws.ManagedIdentity != nil
	if e.managed != managed {
		e.t.Fatalf("named acquisition=%v, want %v", managed, e.managed)
	}
	var spec struct {
		Task       struct{ Title, Description string }
		AgentGuide string `json:"agent_guide"`
	}
	if err := json.Unmarshal(lease.TaskSpec, &spec); err != nil {
		e.t.Fatal(err)
	}
	for _, text := range []string{"# Task: Preserve payload", "SCOPE:", "Assigned Task ID: " + e.taskID, "Keep pkg/widget.go behavior intact.", "Preserve the fixture behavior."} {
		if !strings.Contains(spec.Task.Description, text) {
			e.t.Errorf("prompt framing dropped %q", text)
		}
	}
	if spec.Task.Title != "Preserve payload" || spec.AgentGuide != "keep existing guide" {
		e.t.Error("prompt augmentation changed unrelated payload")
	}
	marker := "Likely In-Scope Files/Packages:\n- pkg/widget.go\n\n"
	_, rest, ok := strings.Cut(spec.Task.Description, marker)
	if !ok {
		e.t.Fatalf("instruction boundary missing in delivered description: %s", spec.Task.Description)
	}
	instructions, _, ok := strings.Cut(rest, "\n\n---\n\n")
	if !ok {
		e.t.Fatal("task description separator missing")
	}
	if managed {
		instructions = cliexec.PrependNamedResultInstruction(instructions)
	}
	e.instructions = append(e.instructions, instructions)
	return gate.StageOutput{Data: "completed fixture observation"}, nil
}
func capturePromptRun(t *testing.T, s workflowprompt.Scenario, epoch string) workflowprompt.Observation {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "absent"))
	spec := json.RawMessage(`{"task":{"id":"prompt-fixture","title":"Preserve payload","description":"Keep pkg/widget.go behavior intact.","acceptance_criteria":"Preserve the fixture behavior."},"agent_guide":"keep existing guide"}`)
	b := newVerificationWorkflowBackend(spec, "prompt-"+epoch, s.TaskID, "")
	lease := b.leases[0]
	lease.Workflow.StartState = s.State
	lease.Workflow.TargetState = "verified"
	if s.State == "needs_design" || s.State == "design_ready" {
		lease.Workflow.ProcessYAML = string(singlePromptFixtureWorkflow(workflows.MustRead("software-engineering"), s.State))
		lease.Workflow.TargetState = "prompt_done"
	}
	if s.Mode == "auto-rewind" {
		lease.Workflow.TargetState = "reviewing"
		lease.Workflow.ProcessYAML = strings.Replace(lease.Workflow.ProcessYAML, "gate_bindings:\n", "gate_bindings:\n  - transition: {from: verified, to: reviewing}\n    gate: post_inspect\n    auto: true\n", 1)
	}
	var provisioner executor.Provisioner = &fixedWorkspaceProvisioner{root: t.TempDir()}
	ctx := t.Context()
	if s.Managed {
		provisioner = promptManagedProvisioner(t, lease)
		ctx = withPromptFixtureGrant(ctx, lease)
	}
	decls := promptManifestDeclarations(t, s.ProviderCapabilities)
	extractor := &promptCapabilityExtractor{PromptContextExtractor: workflow.NewPromptContextExtractor(), capabilities: decls}
	gates := &promptCapabilityGates{capabilities: promptGateDeclarations(t, s.GateCapabilities), mode: s.Mode}
	engine := &promptCaptureEngine{t: t, taskID: s.TaskID, managed: s.Managed}
	runner := coreworker.NewWorkflowRunner(b, func(string) (executor.RuntimeEngine, error) { return engine, nil }, provisioner, gates)
	runner.SetPromptContextExtractor(extractor)
	err := runner.RunWorkflow(ctx, lease)
	if err != nil {
		return workflowprompt.Observation{Instructions: engine.instructions, Error: err.Error()}
	}
	return workflowprompt.Observation{Instructions: engine.instructions}
}

func withPromptFixtureGrant(ctx context.Context, lease *executor.TaskLease) context.Context {
	binding := executor.LeaseBinding{Run: lease.Run, TaskID: lease.TaskID, ExecutionID: lease.ExecutionID, Lease: executor.ProvisionOptsFromLease(*lease).Lease}
	return executor.WithManagedEntryCheck(executor.WithLeaseBinding(ctx, binding), context.Cause)
}

func promptManifestDeclarations(t *testing.T, offers map[string][]string) map[string][]string {
	t.Helper()
	raw, err := os.ReadFile("../plugin.yaml")
	if err != nil {
		t.Fatal(err)
	}
	m, err := plugin.ParseManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for component, names := range offers {
		c := m.Components.Get(component)
		if c == nil || !c.Enabled {
			t.Fatalf("fixture component %s is not in the actual manifest", component)
		}
		for _, wanted := range names {
			for _, d := range c.Capabilities {
				if d.Name == wanted {
					out[component] = append(out[component], d.Name)
				}
			}
		}
	}
	return out
}
func promptGateDeclarations(t *testing.T, offers map[string][]string) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for gateName, names := range offers {
		out[gateName] = promptManifestDeclarations(t, map[string][]string{"gates": names})["gates"]
	}
	return out
}
func promptManagedProvisioner(t *testing.T, lease *executor.TaskLease) executor.Provisioner {
	t.Helper()
	repo := t.TempDir()
	promptGit(t, repo, "init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "widget.txt"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	promptGit(t, repo, "add", "widget.txt")
	promptGit(t, repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "base")
	lease.Contract.RepoURL = repo
	base := t.TempDir()
	if err := os.Chmod(base, 0700); err != nil {
		t.Fatal(err)
	}
	p, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: base, SourceRoot: repo, Lease: &executor.ManagedWorktreeLease{Ref: executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}, HeartbeatInterval: time.Second, ServerTime: time.Now().UTC()}})
	if err != nil {
		t.Fatal(err)
	}
	return p
}
func promptGit(t *testing.T, root string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fixture git %v: %v\n%s", args, err, out)
	}
}

func TestWorkflowPromptConformance(t *testing.T) {
	workflowprompt.RunConformance(promptTestT{t}, promptRuntimeAdapter{})
}
func TestWorkflowPromptSupportedBaseline(t *testing.T) {
	for _, c := range workflowprompt.Cases() {
		if strings.HasPrefix(c.ID, "all-supported/") {
			t.Run(c.ID, func(t *testing.T) {
				ct := promptTestT{t}
				workflowprompt.AssertCase(ct, c.ID, promptRuntimeAdapter{}.Observe(ct, c.Scenario))
			})
		}
	}
}
func TestWorkflowPromptFrozenTemplates(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	def, err := process.ParseProcessYAML(workflows.MustRead("software-engineering"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ state, file string }{{"needs_design", "design-supported"}, {"in_progress", "implementation-supported"}, {"implement_design", "implementation-supported"}, {"design_ready", "independent-review"}} {
		b, err := os.ReadFile("../../../sdlc-contract/workflowprompt/testdata/" + tc.file + ".golden")
		if err != nil {
			t.Fatal(err)
		}
		state := def.States[tc.state]
		support := process.PromptSupport{
			Run:        []string{"workspace:named-result-v1", "workspace:managed-evidence-v1"},
			Providers:  promptManifestDeclarations(t, map[string][]string{"daemon": {workflowprompt.Attestation}}),
			Gates:      promptGateDeclarations(t, map[string][]string{"verification": {workflowprompt.NoChange}, "acceptance_check": {workflowprompt.NoChange}}),
			BoundGates: []string{"verification", "acceptance_check"},
		}
		got := state.PromptSections.Select(state.PromptTemplate, support)
		if tc.file == "implementation-supported" {
			got = cliexec.PrependNamedResultInstruction(got)
		}
		if got != string(b) {
			t.Errorf("%s selected baseline bytes differ from frozen golden", tc.state)
		}
		t.Logf("%s SHA256 %x", tc.file, sha256.Sum256(b))
	}
}

// This compatibility test reads the legacy scalar fields as an older consumer
// does. New YAML must preserve the complete neutral fallback.
func TestWorkflowPromptLegacyFallback(t *testing.T) {
	def, err := process.ParseProcessYAML(workflows.MustRead("software-engineering"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range workflowprompt.Cases() {
		if c.ID == "no-features/needs_design" || c.ID == "no-features/in_progress" {
			t.Run(c.ID, func(t *testing.T) {
				workflowprompt.AssertCase(promptTestT{t}, c.ID, workflowprompt.Observation{Instructions: []string{strings.ReplaceAll(def.States[c.Scenario.State].PromptTemplate, "{task_id}", c.Scenario.TaskID)}})
			})
		}
	}
}
func TestWorkflowPromptCorpus(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	var states []string
	for _, name := range sdlccontract.Names() {
		raw, err := sdlccontract.Read(name)
		if err != nil {
			t.Fatal(err)
		}
		def, err := process.ParseProcessYAML(raw)
		if err != nil {
			t.Fatal(err)
		}
		for key, s := range def.States {
			body := s.PromptTemplate
			sections := reflect.ValueOf(s).FieldByName("PromptSections")
			if sections.IsValid() && !sections.IsZero() {
				body += fmt.Sprint(sections.Interface())
			}
			if strings.Contains(body, "new independent attestation") || strings.Contains(body, "<weft-no-change>") || strings.Contains(body, "Independently review the exact stored design") {
				states = append(states, name+"/"+key)
			}
			for _, marker := range []string{"designs attest", "<weft-no-change>", "Commit your changes locally"} {
				if strings.Contains(s.RetryPrompt, marker) {
					t.Errorf("unconditional retry instruction %s/%s: %s", name, key, marker)
				}
			}
		}
	}
	sort.Strings(states)
	expected := []string{"software-engineering/design_ready", "software-engineering/implement_design", "software-engineering/in_progress", "software-engineering/needs_design"}
	if !reflect.DeepEqual(states, expected) {
		t.Errorf("canonical literal corpus changed (%v), want %v; update observation coverage, never silently lose cases", states, expected)
	}
	t.Logf("affected canonical state prompt bodies: %v", states)
}
