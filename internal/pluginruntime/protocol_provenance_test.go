package pluginruntime

import (
	"encoding/json"
	"testing"

	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/provenance"
)

func TestNewProtocolProvenanceReporterNilRouter(t *testing.T) {
	if NewProtocolProvenanceReporter(nil) != nil {
		t.Fatal("NewProtocolProvenanceReporter(nil) returned non-nil")
	}
}

func TestProtocolProvenanceReporterActiveProvenanceRoundTrips(t *testing.T) {
	router, _ := newProtocolTestRouter(t, "daemon", func(req *plugin.Request) (json.RawMessage, *plugin.ProtocolError, error) {
		if req.Method != daemon.MethodActiveProvenance {
			t.Fatalf("unexpected daemon method %q", req.Method)
		}
		var params daemon.ActiveProvenanceParams
		decodeTestParams(t, *req, &params)
		if params.RepoRoot != "/repo" {
			t.Fatalf("repo_root = %q, want /repo", params.RepoRoot)
		}
		return marshalTestResult(t, daemon.ActiveProvenanceResult{
			PolicyOwner: "weft-local",
			Statuses: []provenance.ProvenanceStatus{{
				ActiveSessionID:    "sess-1",
				TaskID:             "task-1",
				PrimerStatus:       provenance.PrimerStatusMissing,
				PrimerStatusDetail: "required primer is unsatisfied",
				PolicyOwner:        "weft-local",
				NextAction:         "satisfy the prerequisite",
			}},
		}), nil, nil
	})

	reporter := NewProtocolProvenanceReporter(router)
	rows, err := reporter.ActiveProvenance(t.Context(), "/repo")
	if err != nil {
		t.Fatalf("ActiveProvenance: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows length = %d, want 1", len(rows))
	}
	if rows[0].PrimerStatusDetail != "required primer is unsatisfied" {
		t.Fatalf("PrimerStatusDetail = %q", rows[0].PrimerStatusDetail)
	}
	if got := reporter.PolicyOwner(); got != "weft-local" {
		t.Fatalf("PolicyOwner = %q, want weft-local", got)
	}
}

func TestProtocolProvenanceReporterPolicyOwnerFetchesLazily(t *testing.T) {
	router, transport := newProtocolTestRouter(t, "daemon", func(req *plugin.Request) (json.RawMessage, *plugin.ProtocolError, error) {
		if req.Method != daemon.MethodActiveProvenance {
			t.Fatalf("unexpected daemon method %q", req.Method)
		}
		var params daemon.ActiveProvenanceParams
		decodeTestParams(t, *req, &params)
		if params.RepoRoot != "" {
			t.Fatalf("repo_root = %q, want empty", params.RepoRoot)
		}
		return marshalTestResult(t, daemon.ActiveProvenanceResult{
			PolicyOwner: "weft-local",
			Statuses:    []provenance.ProvenanceStatus{{PrimerStatus: provenance.PrimerStatusNoActiveSession}},
		}), nil, nil
	})

	reporter := NewProtocolProvenanceReporter(router)
	if got := reporter.PolicyOwner(); got != "weft-local" {
		t.Fatalf("PolicyOwner = %q, want weft-local", got)
	}
	if got := reporter.PolicyOwner(); got != "weft-local" {
		t.Fatalf("cached PolicyOwner = %q, want weft-local", got)
	}
	if len(transport.seen) != 1 {
		t.Fatalf("route count = %d, want 1", len(transport.seen))
	}
}
