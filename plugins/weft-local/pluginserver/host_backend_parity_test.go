package pluginserver_test

// Parity tests proving the HOST's protocol-backed worker backends
// (runcomposition.NewPluginRetryPolicyBackend / cli.NewPluginPromptContextBackend),
// when routed through this plugin's REAL daemon.retry_* / daemon.prompt_*
// handlers, reproduce the in-process SDLC oracle (workflow.Provider /
// workflow.NewPromptContextExtractor) exactly. Relocated from
// internal/cli/daemon_worker_*_backend_test.go in the R3 host-test
// neutralization: the in-process oracle and the wire handlers are both
// plugin-owned, so the parity pin lives with the plugin. The host keeps its
// own plugin-free degradation and import-boundary tests.

import (
	"context"
	"reflect"
	"testing"

	"wefthq.dev/weft/core/gate"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/cli"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
	"wefthq.dev/weft/plugins/weft-local/workflow"
)

// registryDaemonRouter is a runcomposition.DaemonRouter that dispatches RouteDaemon
// requests to an in-process plugin Registry — i.e. it invokes the REAL plugin
// retry/prompt handlers without spawning a subprocess. This lets the parity
// tests prove that the host's protocol-backed providers, going through the
// actual wire shapes and the actual plugin handlers, reproduce what the
// in-process SDLC implementations produce.
type registryDaemonRouter struct {
	registry *pluginserver.Registry
}

func (r *registryDaemonRouter) RouteDaemon(ctx context.Context, req *plugin.Request) (*plugin.Response, error) {
	result, err := r.registry.HandleRequest(ctx, req.RequestID, "daemon", req.Method, req.Params)
	if err != nil {
		return nil, err
	}
	return &plugin.Response{Type: plugin.TypeResponse, RequestID: req.RequestID, Result: result}, nil
}

func newProtocolBackedProvider() coreworker.RetryPolicyProvider {
	registry := pluginserver.NewRegistry()
	pluginserver.RegisterDaemonRetryHandlers(registry, nil)
	return runcomposition.NewPluginRetryPolicyBackend(&registryDaemonRouter{registry: registry})
}

func newProtocolBackedPromptExtractor() coreworker.PromptContextExtractor {
	registry := pluginserver.NewRegistry()
	pluginserver.RegisterDaemonPromptHandlers(registry, nil)
	return cli.NewPluginPromptContextBackend(&registryDaemonRouter{registry: registry})
}

// promptParityFixtures returns task specs covering each SDLC shape the host
// worker used to sniff in-process: nested hydrated-quest envelope, flat task_*
// fields, and a bare/unrecognised spec (default branch).
func promptParityFixtures() [][]byte {
	return [][]byte{
		[]byte(`{"task":{"id":"T1","title":"Quest","description":"core/foo.go work","acceptance_criteria":"- ships"},"process":{"current_state":"implement"}}`),
		[]byte(`{"task_id":"T2","task_title":"Flat","task_description":"flat body","acceptance_criteria":"- flat ac"}`),
		[]byte(`{"some":"other"}`),
	}
}

// TestPromptContextParity_ProtocolReproducesInProcessExtract is THE acceptance
// test for Extract: the protocol-backed host extractor reproduces the in-process
// SDLC extractor's PromptFields for every spec shape.
func TestPromptContextParity_ProtocolReproducesInProcessExtract(t *testing.T) {
	t.Parallel()
	protocol := newProtocolBackedPromptExtractor()
	inProcess := workflow.NewPromptContextExtractor()

	for i, spec := range promptParityFixtures() {
		got := protocol.Extract(spec)
		want := inProcess.Extract(spec)
		if got != want {
			t.Errorf("fixture[%d] Extract = %+v, want %+v", i, got, want)
		}
	}
}

// TestPromptContextParity_ProtocolReproducesInProcessAugment is THE acceptance
// test for Augment: the protocol-backed host extractor reproduces the in-process
// SDLC extractor's augmented spec bytes for every spec shape — proving the
// rendered prompt injection is byte-identical across the protocol boundary.
func TestPromptContextParity_ProtocolReproducesInProcessAugment(t *testing.T) {
	t.Parallel()
	protocol := newProtocolBackedPromptExtractor()
	inProcess := workflow.NewPromptContextExtractor()

	const taskID, title, augmented = "TID", "Title", "PREAMBLE\n\n---\n\nbody"
	for i, spec := range promptParityFixtures() {
		got := protocol.Augment(spec, taskID, title, augmented)
		want := inProcess.Augment(spec, taskID, title, augmented)
		if string(got) != string(want) {
			t.Errorf("fixture[%d] Augment = %s, want %s", i, got, want)
		}
	}
}

// parityFixture returns a violation set plus the in-process annotation form
// (workflow.ViolationPolicy values — exactly what the local gates attach) and
// covers every disposition: AUTO_FIX, HUMAN_DECISION, ESCALATE, and an
// unannotated nil.
func parityFixture() ([]gate.Violation, []any) {
	violations := []gate.Violation{
		{Type: "style", Description: "fmt", Severity: "low"},
		{Type: "arch", Description: "choose backend", Severity: "high"},
		{Type: "scope", Description: "consult KB then escalate", Severity: "high"},
		{Type: "style", Description: "long line", Severity: "low"},
	}
	annotations := []any{
		workflow.ViolationPolicy{ActionClass: workflow.ActionAutoFix},
		workflow.ViolationPolicy{ActionClass: workflow.ActionHumanDecision, Question: "Which backend?", Options: []string{"A", "B"}},
		workflow.ViolationPolicy{ActionClass: workflow.ActionEscalate, RequestEscalation: true},
		nil,
	}
	return violations, annotations
}

// TestRetryPolicyParity_ProtocolReproducesInProcessBuckets is THE acceptance
// test: it asserts the protocol-backed host provider reproduces the in-process
// workflow.Provider's ClassifyForRetry / ShouldEscalate / Partition /
// EscalationPrompt results for a representative violation set.
func TestRetryPolicyParity_ProtocolReproducesInProcessBuckets(t *testing.T) {
	t.Parallel()
	protocol := newProtocolBackedProvider()
	inProcess := workflow.NewProvider()

	violations, annotations := parityFixture()
	const gateName = "design_review"
	const fallback = "fallback question"

	// ClassifyForRetry parity.
	gotLabels := protocol.ClassifyForRetry(violations, annotations)
	wantLabels := inProcess.ClassifyForRetry(violations, annotations)
	if !reflect.DeepEqual(gotLabels, wantLabels) {
		t.Errorf("ClassifyForRetry labels = %v, want %v", gotLabels, wantLabels)
	}

	// ShouldEscalate parity.
	if got, want := protocol.ShouldEscalate(violations, annotations), inProcess.ShouldEscalate(violations, annotations); got != want {
		t.Errorf("ShouldEscalate = %v, want %v", got, want)
	}

	// Partition parity. The protocol provider rebuilds the partitioned subsets
	// from plugin-returned indices against the HOST's own violation+annotation
	// slices, so the violations must match exactly and the annotations must
	// realign to the SAME in-process ViolationPolicy values.
	gotAutoFix, gotAutoAnn, gotEscalate, gotEscAnn := protocol.Partition(gateName, violations, annotations)
	wantAutoFix, wantAutoAnn, wantEscalate, wantEscAnn := inProcess.Partition(gateName, violations, annotations)

	if !reflect.DeepEqual(gotAutoFix, wantAutoFix) {
		t.Errorf("Partition autoFix = %v, want %v", gotAutoFix, wantAutoFix)
	}
	if !reflect.DeepEqual(gotEscalate, wantEscalate) {
		t.Errorf("Partition escalate = %v, want %v", gotEscalate, wantEscalate)
	}
	if !reflect.DeepEqual(gotAutoAnn, wantAutoAnn) {
		t.Errorf("Partition autoFix annotations = %v, want %v", gotAutoAnn, wantAutoAnn)
	}
	if !reflect.DeepEqual(gotEscAnn, wantEscAnn) {
		t.Errorf("Partition escalate annotations = %v, want %v", gotEscAnn, wantEscAnn)
	}

	// Concrete expectation: indices 0,3 -> auto-fix; 1,2 -> escalate.
	if len(gotAutoFix) != 2 || len(gotEscalate) != 2 {
		t.Fatalf("expected 2 auto-fix + 2 escalate, got %d + %d", len(gotAutoFix), len(gotEscalate))
	}

	// EscalationPrompt parity. The first escalate violation (index 1) carries
	// the question + options.
	gotQ, gotOpts := protocol.EscalationPrompt(gateName, gotEscalate, gotEscAnn, fallback)
	wantQ, wantOpts := inProcess.EscalationPrompt(gateName, wantEscalate, wantEscAnn, fallback)
	if gotQ != wantQ {
		t.Errorf("EscalationPrompt question = %q, want %q", gotQ, wantQ)
	}
	if !reflect.DeepEqual(gotOpts, wantOpts) {
		t.Errorf("EscalationPrompt options = %v, want %v", gotOpts, wantOpts)
	}
	if wantQ != "Which backend?" {
		t.Errorf("sanity: in-process question = %q, want %q", wantQ, "Which backend?")
	}
}
