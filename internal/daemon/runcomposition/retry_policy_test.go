package runcomposition

import (
	"context"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/plugin"
)

// The protocol-vs-in-process parity tests for the retry-policy backend
// (host NewPluginRetryPolicyBackend × the plugin's real daemon.retry_*
// handlers and in-process workflow.Provider oracle) live with the plugin in
// plugins/weft-local/pluginserver/host_backend_parity_test.go. This file
// keeps only the host-side behavior that needs no plugin import.

// assertFileHasNoImportPrefix fails if the given source file (relative to the
// package dir) imports any path with the given prefix.
func assertFileHasNoImportPrefix(t *testing.T, file, prefix string) {
	t.Helper()
	fset := token.NewFileSet()
	af, err := parser.ParseFile(fset, file, nil, parser.ImportsOnly)
	if err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}
	for _, imp := range af.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			t.Fatalf("unquote import in %s: %v", file, err)
		}
		if strings.HasPrefix(path, prefix) {
			pos := fset.Position(imp.Pos())
			t.Errorf("%s:%d imports %q (forbidden prefix %q): retry classification must route over the daemon.* protocol, not via an in-process SDLC import",
				pos.Filename, pos.Line, path, prefix)
		}
	}
}

// degradeFixture returns a violation set plus opaque annotation values. The
// fail-open path under test never interprets annotations (the router error
// short-circuits first), so neutral placeholder values are sufficient.
func degradeFixture() ([]gate.Violation, []any) {
	violations := []gate.Violation{
		{Type: "style", Description: "fmt", Severity: "low"},
		{Type: "arch", Description: "choose backend", Severity: "high"},
		{Type: "scope", Description: "consult KB then escalate", Severity: "high"},
		{Type: "style", Description: "long line", Severity: "low"},
	}
	annotations := []any{
		map[string]any{"action_class": "AUTO_FIX"},
		map[string]any{"action_class": "HUMAN_DECISION", "question": "Which backend?", "options": []string{"A", "B"}},
		map[string]any{"action_class": "ESCALATE", "request_escalation": true},
		nil,
	}
	return violations, annotations
}

// TestRetryPolicyBackend_DegradesOnRouterError verifies the host provider's
// fail-open behavior: a routing error yields the permissive default
// (everything auto-fix, no escalation, empty prompt) rather than bricking the
// revision loop.
func TestRetryPolicyBackend_DegradesOnRouterError(t *testing.T) {
	backend := NewPluginRetryPolicyBackend(errorDaemonRouter{})
	violations, annotations := degradeFixture()

	labels := backend.ClassifyForRetry(violations, annotations)
	if len(labels) != len(violations) {
		t.Errorf("labels len = %d, want %d", len(labels), len(violations))
	}
	for i, l := range labels {
		if l != "" {
			t.Errorf("label[%d] = %q, want empty on degrade", i, l)
		}
	}
	if backend.ShouldEscalate(violations, annotations) {
		t.Errorf("ShouldEscalate = true, want false on degrade")
	}
	autoFix, autoAnn, escalate, escAnn := backend.Partition("g", violations, annotations)
	if len(autoFix) != len(violations) || len(escalate) != 0 {
		t.Errorf("degraded Partition = %d auto / %d escalate, want all auto-fix", len(autoFix), len(escalate))
	}
	if len(autoAnn) != len(violations) {
		t.Errorf("degraded autoFix annotations len = %d, want %d", len(autoAnn), len(violations))
	}
	if escAnn != nil {
		t.Errorf("degraded escalate annotations = %v, want nil", escAnn)
	}
	q, opts := backend.EscalationPrompt("g", violations, annotations, "")
	if q != "" || opts != nil {
		t.Errorf("degraded EscalationPrompt = (%q, %v), want empty so caller falls back", q, opts)
	}
}

type errorDaemonRouter struct{}

func (errorDaemonRouter) RouteDaemon(_ context.Context, _ *plugin.Request) (*plugin.Response, error) {
	return nil, context.DeadlineExceeded
}

// TestRetryPolicyBackend_NoPluginWorkflowImport asserts the host retry-policy
// backend file does not import any plugins/weft-local package. This locks the
// domain-neutrality AC: classification routes over the protocol, not via an
// in-process SDLC import. (The parity tests legitimately import the plugin to
// construct the in-process oracle; they live with the plugin in
// plugins/weft-local/pluginserver.)
func TestRetryPolicyBackend_NoPluginWorkflowImport(t *testing.T) {
	assertFileHasNoImportPrefix(t, "retry_policy.go", "wefthq.dev/weft/plugins/weft-local")
}

type findingRouter struct {
	t     *testing.T
	calls int
}

func (r *findingRouter) RouteDaemon(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	r.calls++
	if strings.Contains(string(req.Params), "sk-") || !strings.Contains(string(req.Params), "safe [REDACTED]") {
		r.t.Error("retry request exposed an unmasked finding")
	}
	return nil, context.DeadlineExceeded
}
func TestRetryFindingRedacted(t *testing.T) {
	r := &findingRouter{t: t}
	p := NewPluginRetryPolicyBackend(r)
	v := []gate.Violation{{Description: "safe sk-" + strings.Repeat("x", 20)}}
	p.ShouldEscalate(v, nil)
	p.EscalationPrompt("review", v, nil, "")
	if r.calls != 2 || !strings.Contains(v[0].Description, "sk-") {
		t.Fatal("missing calls or mutated verdict")
	}
}
