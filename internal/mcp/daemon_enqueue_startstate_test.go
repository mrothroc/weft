package mcp_test

import (
	"context"
	"testing"

	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/processfixture"
)

// foreignVocabProcessYAML declares states unrelated to any SDLC task status
// (working/checked) — the shape the e2e `availability` capstone process uses.
var foreignVocabProcessYAML = []byte(`process:
  name: custom-foreign-vocab
  version: "1.0"
  description: "states unrelated to SDLC task vocabulary"
states:
  - name: working
  - name: checked
    terminal: true
    terminal_kind: success
    terminal_order: 0
initial: working
transitions:
  - from: working
    to: [checked]
universal_transitions: []
gate_bindings: []
preconditions: []
gates: {}
`)

func newForeignVocabResolver(t *testing.T) *process.ProcessResolver {
	t.Helper()
	provider := process.NewProcessProviderFromMap(map[string][]byte{
		"simple-pipeline":      processfixture.SimplePipelineProcessYAML,
		"custom-foreign-vocab": foreignVocabProcessYAML,
	})
	resolver, err := process.NewProcessResolver(context.Background(), t.TempDir(), provider)
	if err != nil {
		t.Fatalf("failed to create process resolver: %v", err)
	}
	return resolver
}

func TestResolveWorkflowSpec_AlwaysProcessInitial(t *testing.T) {
	// The subtests this replaces (known_state_is_copied,
	// unknown_state_falls_back_to_initial, and
	// foreign_vocabulary_status_falls_back_to_initial) asserted the host's
	// status-hint matching against the definition's states — ADR 0014's
	// accepted cost, removed by ADR 0015. resolveWorkflowSpec no longer takes a
	// status at all: the start state is now supplied by the plugin at the call
	// site (applyPluginStartState), so this helper always returns the
	// definition's initial state.
	tool := mcp.NewDaemonToolWithDeps(nil, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		ProcessResolver: newForeignVocabResolver(t),
	})

	for _, tc := range []struct {
		process string
		want    string
	}{
		{"simple-pipeline", "pending"},
		{"custom-foreign-vocab", "working"},
	} {
		t.Run(tc.process, func(t *testing.T) {
			spec, resolvedName, err := mcp.ResolveWorkflowSpecForTest(tool, tc.process)
			if err != nil {
				t.Fatal(err)
			}
			if spec == nil {
				t.Fatal("spec is nil")
			}
			if spec.StartState != tc.want {
				t.Errorf("StartState = %q, want %q (the definition's initial state)", spec.StartState, tc.want)
			}
			// The resolved definition's name travels with the spec so the
			// agreement check never re-resolves. It is the name the YAML
			// declares, which for these fixtures equals the requested key.
			if resolvedName != tc.process {
				t.Errorf("resolved name = %q, want %q (the definition's declared name)", resolvedName, tc.process)
			}
		})
	}
}
