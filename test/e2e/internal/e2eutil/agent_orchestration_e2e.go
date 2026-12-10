package e2eutil

import (
	"os"
	"path/filepath"
	"testing"
)

// writeUngatedProcess writes a process.yaml to dir/.weft/ that has
// the full software-engineering states but with advisory-only gates
// (auto: false), allowing manual status updates in tests that simulate
// design review approval without a real BFF.
func WriteUngatedProcess(t *testing.T, dir string) {
	t.Helper()
	weftDir := filepath.Join(dir, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := `process:
  name: software-engineering-test
  version: "1.0"
  description: "Test variant: advisory gates only"

states:
  - name: todo
  - name: claimed
  - name: needs_design
  - name: design_ready
  - name: ready_for_implementation
  - name: in_progress
  - name: completed
    terminal: true
    terminal_kind: success
  - name: cancelled
    terminal: true
    terminal_kind: failure
  - name: blocked

initial: todo

transitions:
  - from: todo
    to: [claimed, needs_design, blocked]
  - from: claimed
    to: [in_progress, needs_design, todo, blocked]
  - from: in_progress
    to: [completed, blocked, todo]
  - from: needs_design
    to: [design_ready, claimed]
  - from: design_ready
    to: [ready_for_implementation, needs_design]
  - from: ready_for_implementation
    to: [claimed, todo]
  - from: blocked
    to: [todo]
  - from: completed
    to: [todo]
  - from: cancelled
    to: [todo]

universal_transitions: [cancelled]

params:
  claim_timeout: 30m
`
	if err := os.WriteFile(filepath.Join(weftDir, "process.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
}
