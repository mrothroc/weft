package sharedtasks_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/sharedtasks"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	shared "wefthq.dev/weft/plugins/weft-local/sharedhandlers/tasks"
	sdlccontract "wefthq.dev/weft/sdlc-contract"
)

// Two claimable states declared out of lexical order, neither of which is in
// the default SDLC claimable list.
const queueProcessYAML = `process:
  name: queue-pipeline
  version: "1.0"
  description: "Custom process whose claimable states differ from the default"
states:
  - name: queued
    claimable: true
    claim_target: working
  - name: backlog
    claimable: true
    claim_target: working
  - name: working
  - name: done
    terminal: true
    terminal_kind: success
    terminal_order: 0
initial: backlog
transitions:
  - from: backlog
    to: [queued, working]
  - from: queued
    to: [working]
  - from: working
    to: [done]
  - from: done
    to: [backlog]
universal_transitions: []
gate_bindings: []
preconditions: []
gates: {}
hints: {}
params:
  claim_timeout: 30m
  max_attempts: 3
  poison_task_escalation: false
`

// claimHandlerUnderProcess wires the adapter to a real resolver and a project
// that selects processName.
func claimHandlerUnderProcess(t *testing.T, processName string, source []byte) (*shared.Handler, string) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	store, err := sqlite.New(filepath.Join(dir, "test.db"), dir, false)
	if err != nil {
		t.Fatalf("sqlite.New: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	project, err := store.CreateProject(ctx, model.CreateProject{Name: processName, ProcessName: processName})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	resolver, err := process.NewProcessResolver(ctx, dir, process.NewProcessProviderFromMap(map[string][]byte{
		processName: source,
	}))
	if err != nil {
		t.Fatalf("NewProcessResolver: %v", err)
	}
	return sharedtasks.New(sharedtasks.LocalDeps{ProjectStore: store, ProcessResolver: resolver}), project.ID
}

func TestIsClaimableRefusalNamesResolvedProcessClaimableStates(t *testing.T) {
	ctx := context.Background()
	h, projectID := claimHandlerUnderProcess(t, "queue-pipeline", []byte(queueProcessYAML))

	ok, err := h.Process.IsClaimable(ctx, &shared.Task{ID: "t1", ProjectID: projectID, Status: shared.Status("working")})
	if ok || !errors.Is(err, shared.ErrInvalid) {
		t.Fatalf("IsClaimable(working) = %v, %v; want false with ErrInvalid", ok, err)
	}
	want := `cannot claim task in status "working"; process "queue-pipeline" allows claiming only from "backlog" or "queued"`
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("refusal = %q\nwant it to contain %q", err, want)
	}
	for _, defaultState := range []string{"todo", "ready_for_implementation", "needs_design"} {
		if strings.Contains(err.Error(), defaultState) {
			t.Errorf("refusal %q names default SDLC state %q absent from the resolved process", err, defaultState)
		}
	}

	ok, err = h.Process.IsClaimable(ctx, &shared.Task{ID: "t2", ProjectID: projectID, Status: shared.Status("queued")})
	if !ok || err != nil {
		t.Fatalf("IsClaimable(queued) = %v, %v; want true, nil", ok, err)
	}
}

// The resolved default process lists every state it declares claimable,
// including design_resume, which the old hardcoded list omitted.
func TestIsClaimableRefusalUnderResolvedSoftwareEngineeringProcess(t *testing.T) {
	h, projectID := claimHandlerUnderProcess(t, "software-engineering", sdlccontract.MustRead("software-engineering"))
	ok, err := h.Process.IsClaimable(context.Background(), &shared.Task{ID: "t1", ProjectID: projectID, Status: shared.Status("completed")})
	if ok || !errors.Is(err, shared.ErrInvalid) {
		t.Fatalf("IsClaimable(completed) = %v, %v; want false with ErrInvalid", ok, err)
	}
	want := `cannot claim task in status "completed"; process "software-engineering" allows claiming only from "design_resume", "needs_design", "ready_for_implementation", or "todo": `
	if !strings.HasPrefix(err.Error(), want) {
		t.Fatalf("refusal = %q\nwant prefix %q", err, want)
	}
}

// A process that declares no claimable state says so instead of rendering an
// empty list.
func TestIsClaimableRefusalWhenProcessDeclaresNoClaimableStates(t *testing.T) {
	source := strings.NewReplacer("    claimable: true\n", "", "    claim_target: working\n", "").Replace(queueProcessYAML)
	h, projectID := claimHandlerUnderProcess(t, "queue-pipeline", []byte(source))
	ok, err := h.Process.IsClaimable(context.Background(), &shared.Task{ID: "t1", ProjectID: projectID, Status: shared.Status("backlog")})
	if ok || !errors.Is(err, shared.ErrInvalid) {
		t.Fatalf("IsClaimable(backlog) = %v, %v; want false with ErrInvalid", ok, err)
	}
	want := `cannot claim task in status "backlog"; process "queue-pipeline" declares no claimable states: `
	if !strings.HasPrefix(err.Error(), want) {
		t.Fatalf("refusal = %q\nwant prefix %q", err, want)
	}
}

// Without a wired resolver the adapter keeps the legacy claimable map, and its
// refusal text is unchanged.
func TestIsClaimableLegacyRefusalUnchanged(t *testing.T) {
	h := sharedtasks.New(sharedtasks.LocalDeps{})
	ok, err := h.Process.IsClaimable(context.Background(), &shared.Task{ID: "t1", Status: shared.Status("completed")})
	if ok || !errors.Is(err, shared.ErrInvalid) {
		t.Fatalf("IsClaimable(completed) = %v, %v; want false with ErrInvalid", ok, err)
	}
	want := `cannot claim task in status "completed"; must be "todo", "ready_for_implementation", or "needs_design": `
	if !strings.HasPrefix(err.Error(), want) {
		t.Fatalf("legacy refusal = %q\nwant prefix %q", err, want)
	}
}
