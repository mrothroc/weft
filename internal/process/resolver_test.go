package process

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/testutil/processfixture"
)

func testResolverProvider() ProcessProvider {
	return NewProcessProviderFromMap(map[string][]byte{
		"software-engineering": softwareEngineeringProcessYAML(),
		"simple-pipeline":      processfixture.SimplePipelineProcessYAML,
	})
}

func TestProcessResolver_ResolveSoftwareEngineering(t *testing.T) {
	r, err := NewProcessResolver(context.Background(), t.TempDir(), testResolverProvider())
	if err != nil {
		t.Fatalf("NewProcessResolver: %v", err)
	}

	rp, err := r.Resolve("software-engineering")
	if err != nil {
		t.Fatalf("Resolve(software-engineering): %v", err)
	}
	if rp.Definition == nil {
		t.Fatal("expected non-nil Definition")
	}
	if rp.StateMachine == nil {
		t.Fatal("expected non-nil StateMachine")
	}
	if rp.Definition.Name != "software-engineering" {
		t.Errorf("expected name software-engineering, got %q", rp.Definition.Name)
	}
}

func TestProcessResolver_ResolveSimplePipeline(t *testing.T) {
	r, err := NewProcessResolver(context.Background(), t.TempDir(), testResolverProvider())
	if err != nil {
		t.Fatalf("NewProcessResolver: %v", err)
	}

	rp, err := r.Resolve("simple-pipeline")
	if err != nil {
		t.Fatalf("Resolve(simple-pipeline): %v", err)
	}
	if rp.Definition.Name != "simple-pipeline" {
		t.Errorf("expected name simple-pipeline, got %q", rp.Definition.Name)
	}
	// Verify states exist.
	for _, state := range []string{"pending", "processing", "done", "failed"} {
		if _, ok := rp.Definition.States[state]; !ok {
			t.Errorf("expected state %q in simple-pipeline", state)
		}
	}
	// Verify initial state.
	if rp.Definition.Initial != "pending" {
		t.Errorf("expected initial=pending, got %q", rp.Definition.Initial)
	}
	// Verify transitions.
	if !rp.StateMachine.IsLegalTransition("pending", "processing") {
		t.Error("expected pending->processing to be valid")
	}
	if !rp.StateMachine.IsLegalTransition("processing", "done") {
		t.Error("expected processing->done to be valid")
	}
	if !rp.StateMachine.IsLegalTransition("processing", "failed") {
		t.Error("expected processing->failed to be valid")
	}
	if rp.StateMachine.IsLegalTransition("pending", "done") {
		t.Error("expected pending->done to be invalid")
	}
}

func TestProcessResolver_EmptyDefaultsToCoreFallback(t *testing.T) {
	r, err := NewProcessResolver(context.Background(), t.TempDir(), testResolverProvider())
	if err != nil {
		t.Fatalf("NewProcessResolver: %v", err)
	}

	rp, err := r.Resolve("")
	if err != nil {
		t.Fatalf("Resolve(''): %v", err)
	}
	if rp.Definition.Name != FallbackProcessName {
		t.Errorf("expected default to resolve to %q, got %q", FallbackProcessName, rp.Definition.Name)
	}
}

func TestProcessResolver_UnknownNameErrors(t *testing.T) {
	r, err := NewProcessResolver(context.Background(), t.TempDir(), testResolverProvider())
	if err != nil {
		t.Fatalf("NewProcessResolver: %v", err)
	}

	_, err = r.Resolve("nonexistent-process")
	if err == nil {
		t.Fatal("expected error for unknown process name")
	}
}

func TestProcessResolver_CacheConsistency(t *testing.T) {
	r, err := NewProcessResolver(context.Background(), t.TempDir(), testResolverProvider())
	if err != nil {
		t.Fatalf("NewProcessResolver: %v", err)
	}

	rp1, _ := r.Resolve("software-engineering")
	rp2, _ := r.Resolve("software-engineering")
	if rp1 != rp2 {
		t.Error("expected same pointer from cache for repeated calls")
	}
}

func TestProcessResolver_AvailableProcesses(t *testing.T) {
	r, err := NewProcessResolver(context.Background(), t.TempDir(), testResolverProvider())
	if err != nil {
		t.Fatalf("NewProcessResolver: %v", err)
	}

	names := r.AvailableProcesses()
	if len(names) < 3 {
		t.Fatalf("expected at least 3 processes, got %d: %v", len(names), names)
	}
	// Should include the fallback plus both plugin-provided processes.
	found := map[string]bool{}
	for _, n := range names {
		found[n] = true
	}
	for _, want := range []string{"default", "software-engineering", "simple-pipeline"} {
		if !found[want] {
			t.Errorf("expected %q in available processes", want)
		}
	}
}

func TestProcessResolver_ValidationPassesWithKnownGates(t *testing.T) {
	// Register the gates and preconditions that software-engineering references.
	gates := NewGateRegistry()
	// software-engineering YAML references "design_review", "code_review",
	// "verification", "acceptance_check", and "review_clean" gate bindings.
	// HasGate checks all artifact types + cloud gates, so registering as
	// cloud gates suffices.
	gates.RegisterCloudGates("design_review", "code_review", "verification", "acceptance_check", "review_clean")

	preconditions := NewPreconditionRegistry()
	if err := registerSDLCPreconditions(preconditions, testStores{}); err != nil {
		t.Fatalf("registerSDLCPreconditions: %v", err)
	}

	_, err := NewProcessResolver(context.Background(), t.TempDir(), testResolverProvider(),
		WithGateRegistry(gates),
		WithPreconditionRegistry(preconditions),
	)
	if err != nil {
		t.Fatalf("expected no error with all bindings registered, got: %v", err)
	}
}

func TestProcessResolver_ValidationFailsMissingGate(t *testing.T) {
	// Register preconditions but NOT gates.
	gates := NewGateRegistry()
	// Deliberately do not register "design_review", "code_review", or "verification".

	preconditions := NewPreconditionRegistry()
	if err := registerSDLCPreconditions(preconditions, testStores{}); err != nil {
		t.Fatalf("registerSDLCPreconditions: %v", err)
	}

	_, err := NewProcessResolver(context.Background(), t.TempDir(), testResolverProvider(),
		WithGateRegistry(gates),
		WithPreconditionRegistry(preconditions),
	)
	if err == nil {
		t.Fatal("expected error for missing gate bindings")
	}
	if !strings.Contains(err.Error(), "design_review") {
		t.Errorf("error should mention design_review: %v", err)
	}
	if !strings.Contains(err.Error(), "code_review") {
		t.Errorf("error should mention code_review: %v", err)
	}
	if !strings.Contains(err.Error(), "verification") {
		t.Errorf("error should mention verification: %v", err)
	}
}

func TestProcessResolver_ValidationFailsMissingPrecondition(t *testing.T) {
	gates := NewGateRegistry()
	gates.RegisterCloudGates("design_review", "code_review", "verification")

	// Empty precondition registry — "approved_design_if_required" is NOT registered.
	preconditions := NewPreconditionRegistry()

	_, err := NewProcessResolver(context.Background(), t.TempDir(), testResolverProvider(),
		WithGateRegistry(gates),
		WithPreconditionRegistry(preconditions),
	)
	if err == nil {
		t.Fatal("expected error for missing precondition")
	}
	if !strings.Contains(err.Error(), "approved_design_if_required") {
		t.Errorf("error should mention approved_design_if_required: %v", err)
	}
}

func TestProcessResolver_ValidationCollectsAllMissing(t *testing.T) {
	// Empty registries — both gates and preconditions are missing.
	gates := NewGateRegistry()
	preconditions := NewPreconditionRegistry()

	_, err := NewProcessResolver(context.Background(), t.TempDir(), testResolverProvider(),
		WithGateRegistry(gates),
		WithPreconditionRegistry(preconditions),
	)
	if err == nil {
		t.Fatal("expected error for missing bindings")
	}
	errMsg := err.Error()
	// Should list ALL missing items, not just the first.
	for _, want := range []string{"design_review", "code_review", "verification", "approved_design_if_required"} {
		if !strings.Contains(errMsg, want) {
			t.Errorf("error should mention %q: %v", want, err)
		}
	}
}

func TestProcessResolver_ValidationSkippedWithNilRegistries(t *testing.T) {
	// No registries passed — validation is skipped entirely.
	_, err := NewProcessResolver(context.Background(), t.TempDir(), testResolverProvider())
	if err != nil {
		t.Fatalf("expected no error without registries, got: %v", err)
	}
}

func TestProcessResolver_ValidationPassesTriviallyForSimplePipeline(t *testing.T) {
	// simple-pipeline has no gate bindings or preconditions.
	// Even with empty registries, it should pass validation.
	gates := NewGateRegistry()
	preconditions := NewPreconditionRegistry()

	r, err := NewProcessResolver(context.Background(), t.TempDir(), testResolverProvider(),
		WithGateRegistry(gates),
		WithPreconditionRegistry(preconditions),
	)
	if err != nil {
		// The software-engineering process will fail, but let's check simple-pipeline
		// would pass on its own. Use the validateProcessBindings helper directly.
		t.Log("full resolver failed (expected due to SE process); testing simple-pipeline directly")
	}
	// Direct validation test for simple-pipeline.
	_ = r // may be nil
	spDef, err := ParseAndValidate(processfixture.SimplePipelineProcessYAML, "simple-pipeline (test)")
	if err != nil {
		t.Fatalf("parse simple-pipeline: %v", err)
	}
	if err := validateProcessBindings("simple-pipeline", spDef, gates, preconditions); err != nil {
		t.Fatalf("simple-pipeline validation should pass trivially: %v", err)
	}
}

func TestProcessResolver_ProjectWorkflow(t *testing.T) {
	for _, rel := range []string{".weft/process.yaml", ".weft/workflows/default.yaml"} {
		t.Run(rel, func(t *testing.T) {
			root := t.TempDir()
			r, err := NewProcessResolver(context.Background(), root, testResolverProvider())
			if err != nil {
				t.Fatal(err)
			}
			before, err := r.Resolve("")
			if err != nil || before.Definition.Name != "default" {
				t.Fatalf("fallback: %+v, %v", before, err)
			}
			path := filepath.Join(root, rel)
			data := []byte("# exact original bytes\n" + strings.Replace(string(processfixture.SimplePipelineProcessYAML), "name: simple-pipeline", "name: availability", 1))
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"", "availability"} {
				got, err := r.Resolve(name)
				if err != nil {
					t.Errorf("Resolve(%q): %v", name, err)
					continue
				}
				if got.Definition.Name != "availability" || string(got.RawYAML) != string(data) || got.StateMachine == nil {
					t.Errorf("Resolve(%q) did not return active file unchanged: %+v", name, got)
				}
			}
			for _, name := range []string{"default", "simple-pipeline", "unknown"} {
				_, err := r.Resolve(name)
				if err == nil {
					t.Errorf("Resolve(%q) accepted collision", name)
					continue
				}
				for _, want := range []string{name, path, "availability", "omit --workflow", "--workflow availability"} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("collision %q missing %q", err, want)
					}
				}
			}
			if got := r.AvailableProcesses(); !slices.Equal(got, []string{"availability"}) {
				t.Errorf("available = %v", got)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			after, err := r.Resolve("")
			if err != nil || after != before {
				t.Fatalf("cache not restored: %+v %v", after, err)
			}
		})
	}
}

func TestProcessResolver_ProjectWorkflowBindings(t *testing.T) {
	root := t.TempDir()
	gates := NewGateRegistry()
	preconditions := NewPreconditionRegistry()
	r, err := NewProcessResolver(context.Background(), root, nil, WithGateRegistry(gates), WithPreconditionRegistry(preconditions))
	if err != nil {
		t.Fatal(err)
	}
	if active, err := r.ActiveProjectWorkflow(); active != nil || err != nil {
		t.Fatalf("absent: %+v %v", active, err)
	}
	path := filepath.Join(root, ".weft", "process.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	data := `process: {name: availability}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: checked, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [checked]}
gate_bindings:
 - transition: {from: working, to: checked}
   gate: judge
preconditions:
 - transition: {from: working, to: checked}
   check: ready
gates:
 judge: {}
`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	for _, resolve := range []func() (*ResolvedProcess, error){func() (*ResolvedProcess, error) { return r.Resolve("availability") }, r.ActiveProjectWorkflow} {
		_, err := resolve()
		if err == nil {
			t.Fatal("unregistered bindings accepted")
		}
		for _, want := range []string{"availability", `gate "judge"`, `precondition "ready"`} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%v missing %s", err, want)
			}
		}
	}
	if got := r.AvailableProcesses(); len(got) != 0 {
		t.Fatalf("invalid file advertised %v", got)
	}
	gates.RegisterCloudGates("judge")
	if err := preconditions.Register("availability", "ready", func(context.Context, TransitionSubject) error { return nil }); err != nil {
		t.Fatal(err)
	}
	active, err := r.ActiveProjectWorkflow()
	if err != nil || active == nil || active.StateMachine == nil || string(active.RawYAML) != data {
		t.Fatalf("registered bindings: %+v %v", active, err)
	}
}
