package workflows

import (
	"strings"
	"testing"

	sdlccontract "wefthq.dev/weft/sdlc-contract"
)

// TestLifecycleBindings_CoverEveryContractWorkflow asserts that every
// canonical SDLC lifecycle published by sdlc-contract has EXACTLY ONE
// validation binding in lifecycleSchemaBindings — no missing coverage (an
// unvalidated lifecycle could drift from its status authority undetected)
// and no duplicate (which would silently validate the same workflow twice,
// as the old parent-package duplicate did for software-engineering).
func TestLifecycleBindings_CoverEveryContractWorkflow(t *testing.T) {
	counts := make(map[string]int, len(lifecycleSchemaBindings))
	for _, b := range lifecycleSchemaBindings {
		counts[b.workflowName]++
	}

	contractNames := sdlccontract.Names()
	for _, name := range contractNames {
		switch counts[name] {
		case 1:
			// exactly one — good
		case 0:
			t.Errorf("contract workflow %q has no validation binding", name)
		default:
			t.Errorf("contract workflow %q has %d validation bindings, want exactly 1", name, counts[name])
		}
	}

	// Reject bindings for names that are not in the contract — a binding for
	// a non-contract workflow signals drift or a typo.
	contractSet := make(map[string]struct{}, len(contractNames))
	for _, name := range contractNames {
		contractSet[name] = struct{}{}
	}
	for name := range counts {
		if _, ok := contractSet[name]; !ok {
			t.Errorf("validation binding for %q is not a canonical contract workflow", name)
		}
	}
}

// TestLifecycleBindings_StatusSourcesResolve ensures every binding's
// statusSource returns a non-empty status set without error, so a
// misconfigured source (e.g. a renamed schema or model helper) is caught at
// test time rather than at plugin-init panic time.
func TestLifecycleBindings_StatusSourcesResolve(t *testing.T) {
	for _, b := range lifecycleSchemaBindings {
		states, err := b.statusSource()
		if err != nil {
			t.Errorf("statusSource for %q returned error: %v", b.workflowName, err)
			continue
		}
		if len(states) == 0 {
			t.Errorf("statusSource for %q returned no states", b.workflowName)
		}
	}
}

func TestValidateLifecycleWorkflowMap_RejectsUnknownState(t *testing.T) {
	workflows, err := Bundled()
	if err != nil {
		t.Fatalf("Bundled(): %v", err)
	}

	workflows["release-lifecycle"] = []byte(`
process:
  name: release-lifecycle
  version: "1.0"
states:
  - name: planned
  - name: shipped
initial: planned
transitions: []
universal_transitions: []
gate_bindings: []
preconditions: []
gates: {}
params:
  claim_timeout: 30m
  max_attempts: 1
`)

	err = validateLifecycleWorkflowMap(workflows)
	if err == nil {
		t.Fatal("validateLifecycleWorkflowMap returned nil error for unknown state")
	}
	if !strings.Contains(err.Error(), "shipped") {
		t.Fatalf("validateLifecycleWorkflowMap error %q does not mention offending state", err)
	}
}

func TestValidateBundledWorkflows_AllowsBundledDefinitions(t *testing.T) {
	if err := ValidateBundledWorkflows(); err != nil {
		t.Fatalf("ValidateBundledWorkflows returned unexpected error: %v", err)
	}
}

func TestValidateLifecycleWorkflowMap_RejectsSchemaStateMissingFromWorkflow(t *testing.T) {
	workflows, err := Bundled()
	if err != nil {
		t.Fatalf("Bundled(): %v", err)
	}

	workflows["release-lifecycle"] = []byte(`
process:
  name: release-lifecycle
  version: "1.0"
states:
  - name: planned
  - name: in_progress
  - name: deployed
  - name: cancelled
initial: planned
transitions: []
universal_transitions: []
gate_bindings: []
preconditions: []
gates: {}
params:
  claim_timeout: 30m
  max_attempts: 1
`)

	err = validateLifecycleWorkflowMap(workflows)
	if err == nil {
		t.Fatal("validateLifecycleWorkflowMap returned nil error for schema-only state")
	}
	if !strings.Contains(err.Error(), "archived") {
		t.Fatalf("validateLifecycleWorkflowMap error %q does not mention missing workflow state", err)
	}
}
