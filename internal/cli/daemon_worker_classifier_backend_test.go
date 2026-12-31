package cli

import (
	"context"
	"encoding/json"
	"testing"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/plugin"
)

// TestViolationClassifier_ReturnsCanonicalCategory verifies the host maps the
// plugin's category string onto a canonical gate category.
func TestViolationClassifier_ReturnsCanonicalCategory(t *testing.T) {
	router := &cannedDaemonRouter{result: json.RawMessage(`{"category": "security"}`)}
	c := NewPluginViolationClassifier(router)

	cat, err := c.Classify(context.Background(), gate.Violation{Type: "vuln", Description: "sql injection"})
	if err != nil {
		t.Fatalf("Classify err = %v, want nil", err)
	}
	if cat != gate.CategorySecurity {
		t.Errorf("category = %q, want %q", cat, gate.CategorySecurity)
	}
}

// TestViolationClassifier_UnknownCategory maps an unrecognized category to
// unclassified (enrichment must never fail the pipeline).
func TestViolationClassifier_UnknownCategory(t *testing.T) {
	router := &cannedDaemonRouter{result: json.RawMessage(`{"category": "not-a-real-category"}`)}
	c := NewPluginViolationClassifier(router)

	cat, err := c.Classify(context.Background(), gate.Violation{Type: "x"})
	if err != nil {
		t.Fatalf("Classify err = %v, want nil", err)
	}
	if cat != gate.CategoryUnclassified {
		t.Errorf("category = %q, want %q", cat, gate.CategoryUnclassified)
	}
}

// TestViolationClassifier_EmptyCategory maps an empty category to unclassified.
func TestViolationClassifier_EmptyCategory(t *testing.T) {
	router := &cannedDaemonRouter{result: json.RawMessage(`{"category": ""}`)}
	c := NewPluginViolationClassifier(router)

	cat, _ := c.Classify(context.Background(), gate.Violation{Type: "x"})
	if cat != gate.CategoryUnclassified {
		t.Errorf("category = %q, want %q", cat, gate.CategoryUnclassified)
	}
}

// TestViolationClassifier_DegradesOnRouterError returns (unclassified, nil) on a
// routing failure so a classifier outage never blocks the worker.
func TestViolationClassifier_DegradesOnRouterError(t *testing.T) {
	c := NewPluginViolationClassifier(errorDaemonRouter{})
	cat, err := c.Classify(context.Background(), gate.Violation{Type: "x"})
	if err != nil {
		t.Errorf("degraded err = %v, want nil", err)
	}
	if cat != gate.CategoryUnclassified {
		t.Errorf("degraded category = %q, want %q", cat, gate.CategoryUnclassified)
	}
}

// TestClassifierBackend_NoPluginWorkflowImport locks domain-neutrality:
// classification routes over the daemon.* protocol, not via an in-process SDLC
// or LLM import.
func TestClassifierBackend_NoPluginWorkflowImport(t *testing.T) {
	assertFileHasNoImportPrefix(t, "daemon_worker_classifier_backend.go", "wefthq.dev/weft/plugins/weft-local")
}

// cannedDaemonRouter returns a fixed result for every RouteDaemon call and
// counts the calls so cache behavior can be asserted.
type cannedDaemonRouter struct {
	result json.RawMessage
	calls  int
}

func (r *cannedDaemonRouter) RouteDaemon(_ context.Context, _ *plugin.Request) (*plugin.Response, error) {
	r.calls++
	return &plugin.Response{Type: plugin.TypeResponse, Result: r.result}, nil
}

// TestOmegaBackend_NoPluginWorkflowImport locks domain-neutrality: omega lookups
// route over the daemon.* protocol, not via an in-process SDLC import.
func TestOmegaBackend_NoPluginWorkflowImport(t *testing.T) {
	assertFileHasNoImportPrefix(t, "../daemon/runcomposition/omega.go", "wefthq.dev/weft/plugins/weft-local")
}
