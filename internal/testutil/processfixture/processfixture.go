// Package processfixture provides neutral, dependency-free process-definition
// YAML fixtures for host-side resolver/daemon tests.
//
// It is deliberately a leaf package (zero imports) so that white-box tests in
// internal/process can use it without creating an import cycle, and so host
// _test.go files never need to import plugins/weft-local (core-domain-neutrality,
// enforced by lint-core-purity).
//
// These are TEST fixtures, NOT production workflow sources. The canonical
// simple-pipeline workflow lives in plugins/weft-local/workflows and is read
// there via workflows.MustRead("simple-pipeline").
package processfixture

// SingleStageProcessYAML runs one executor stage and completes without gates.
const SingleStageProcessYAML = `process: {name: fixture-workflow}
initial: in_progress
states:
 - {name: todo, claimable: true, claim_target: claimed}
 - {name: claimed}
 - {name: in_progress, executor_action: execute}
 - {name: completed, terminal: true, terminal_kind: success}
 - {name: blocked}
 - {name: escalated, terminal: true, terminal_kind: failure}
transitions:
 - {from: todo, to: [claimed]}
 - {from: claimed, to: [in_progress, todo, blocked]}
 - {from: in_progress, to: [completed, blocked]}
 - {from: completed, to: [todo]}
 - {from: blocked, to: [todo]}
universal_transitions: [escalated]
`

// SimplePipelineProcessYAML is a minimal valid "simple-pipeline" process
// definition for host resolver/daemon wiring tests.
var SimplePipelineProcessYAML = []byte(`process:
  name: simple-pipeline
  version: "1.0"
  description: "Minimal pipeline fixture for host resolver/daemon tests"

states:
  - name: pending
    claimable: true
    claim_target: processing
  - name: processing
  - name: done
    terminal: true
    terminal_kind: success
    terminal_order: 0
  - name: failed
    terminal: true
    terminal_kind: failure
    terminal_order: 0

initial: pending

transitions:
  - from: pending
    to: [processing]
  - from: processing
    to: [done, failed]
  - from: failed
    to: [pending]
  - from: done
    to: [pending]

universal_transitions: []
gate_bindings: []
preconditions: []
gates: {}
hints:
  transition.done: >
    Work completed successfully.
  transition.failed: >
    Work failed. Capture the reason and retry from pending when ready.
params:
  claim_timeout: 30m
  max_attempts: 3
  poison_task_escalation: false
`)
