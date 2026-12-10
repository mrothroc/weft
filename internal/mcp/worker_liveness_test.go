package mcp_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/worker/consumerliveness"
)

// These tests pin the PUBLIC read of the dispatch-consumer pulse
// (`worker action=liveness`): the SAME question the redispatch gate asks,
// answered with the SAME client and the SAME staleness predicate over the SAME
// project root, so a terminal can answer "is a crashed worker still counting as
// a live consumer?" without SQL. The question is NOT "is the PID alive" — that
// is `weft worker list`.
//
// The state set is deliberately FOUR closed values, split exactly the way the
// gate splits its refusals (internal/mcp/daemon_redispatch.go:340-353): a
// provider that could not be consulted is `unavailable`, NOT `absent`, because
// inability to evaluate is not an answer and the two have different remedies.

const livenessReadRoot = "/repo/liveness-read"

// newLivenessReadTool builds the minimal worker tool the read needs: a liveness
// client, the project root the gate would resolve, and a policy that pins the
// clock so state transitions are deterministic.
func newLivenessReadTool(t *testing.T, liveness consumerliveness.Client, policy consumerliveness.Policy) *mcp.WorkerTool {
	t.Helper()
	return mcp.NewWorkerToolWithDeps(nil, mcp.DaemonToolDeps{},
		consumerliveness.NewReader(livenessReadRoot, liveness, policy, nil))
}

// readWorkerLiveness drives the read through the registered MCP action and
// decodes the JSON document it returns.
func readWorkerLiveness(t *testing.T, tool *mcp.WorkerTool) consumerliveness.Report {
	t.Helper()
	res := callDaemonTool(t, tool, map[string]any{"action": "liveness"})
	if res.IsError {
		t.Fatalf("worker_liveness returned an error result: %s", daemonResultText(t, res))
	}
	var report consumerliveness.Report
	if err := json.Unmarshal([]byte(daemonResultText(t, res)), &report); err != nil {
		t.Fatalf("decode worker_liveness document: %v", err)
	}
	return report
}

// TestWorkerLivenessRead_States pins the four closed states and the fields each
// one carries. The clock is injected so the live/stale boundary is exact.
func TestWorkerLivenessRead_States(t *testing.T) {
	base := time.Date(2026, 10, 2, 20, 58, 5, 0, time.UTC)

	tests := []struct {
		name       string
		liveness   consumerliveness.Client
		now        time.Time
		staleAfter time.Duration
		wantState  string
		wantDetail string
	}{
		{
			name:       "live",
			liveness:   &fakeConsumerLiveness{found: true, lastSeen: base.Add(-25 * time.Millisecond), workerID: "w-live"},
			now:        base,
			staleAfter: 50 * time.Millisecond,
			wantState:  consumerliveness.StateLive,
		},
		{
			name:       "live-at-threshold",
			liveness:   &fakeConsumerLiveness{found: true, lastSeen: base.Add(-50 * time.Millisecond), workerID: "w-live"},
			now:        base,
			staleAfter: 50 * time.Millisecond,
			wantState:  consumerliveness.StateLive,
		},
		{
			name:       "stale",
			liveness:   &fakeConsumerLiveness{found: true, lastSeen: base.Add(-time.Second), workerID: "w-stale"},
			now:        base,
			staleAfter: 50 * time.Millisecond,
			wantState:  consumerliveness.StateStale,
			wantDetail: "last pulse",
		},
		{
			name:       "absent",
			liveness:   &fakeConsumerLiveness{found: false},
			now:        base,
			staleAfter: 50 * time.Millisecond,
			wantState:  consumerliveness.StateAbsent,
			wantDetail: "no worker pulse recorded",
		},
		{
			name:       "unavailable-no-client",
			liveness:   nil,
			now:        base,
			staleAfter: 50 * time.Millisecond,
			wantState:  consumerliveness.StateUnavailable,
			wantDetail: "no liveness client configured",
		},
		{
			name:       "unavailable-read-error",
			liveness:   &fakeConsumerLiveness{err: errors.New("dial tcp: connection refused")},
			now:        base,
			staleAfter: 50 * time.Millisecond,
			wantState:  consumerliveness.StateUnavailable,
			wantDetail: "liveness unavailable",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tool := newLivenessReadTool(t, tt.liveness, consumerliveness.Policy{
				StaleAfter: tt.staleAfter,
				Now:        func() time.Time { return tt.now },
			})
			report := readWorkerLiveness(t, tool)

			if report.State != tt.wantState {
				t.Fatalf("state = %q, want %q", report.State, tt.wantState)
			}
			if report.ProjectRoot != livenessReadRoot {
				t.Errorf("project_root = %q, want the gate's own root %q", report.ProjectRoot, livenessReadRoot)
			}
			if report.StaleAfterSeconds != tt.staleAfter.Seconds() {
				t.Errorf("stale_after_seconds = %v, want %v", report.StaleAfterSeconds, tt.staleAfter.Seconds())
			}
			if tt.wantDetail != "" && !strings.Contains(report.Detail, tt.wantDetail) {
				t.Errorf("detail = %q, want it to contain %q", report.Detail, tt.wantDetail)
			}

			switch tt.wantState {
			case consumerliveness.StateUnavailable, consumerliveness.StateAbsent:
				// No row was read, so no row fields may be reported.
				if report.DispatchAdmitted {
					t.Errorf("dispatch_admitted = true for state %q; the gate refuses it", tt.wantState)
				}
				if report.LastSeen != nil || report.WorkerID != "" || report.AgeSeconds != nil {
					t.Errorf("state %q must not report last_seen/worker_id/age_seconds: %+v", tt.wantState, report)
				}
			case consumerliveness.StateStale:
				// A row WAS read: it carries the LAST pulser's id and the pulse time,
				// even though the gate refuses the dispatch.
				if report.DispatchAdmitted {
					t.Errorf("dispatch_admitted = true for state %q; the gate refuses it", tt.wantState)
				}
				if report.LastSeen == nil || report.WorkerID == "" || report.AgeSeconds == nil {
					t.Errorf("stale report must report the row's last_seen/worker_id/age_seconds: %+v", report)
				}
			case consumerliveness.StateLive:
				if !report.DispatchAdmitted {
					t.Errorf("dispatch_admitted = false for a live pulse; the gate admits it")
				}
				if report.LastSeen == nil || report.WorkerID == "" || report.AgeSeconds == nil {
					t.Errorf("live report is missing last_seen/worker_id/age_seconds: %+v", report)
				}
			}
		})
	}
}

// TestWorkerLivenessRead_UnavailableIsNotAbsent is the load-bearing split: a
// provider that could not be consulted must never be reported as a project with
// no pulse, because the two have DIFFERENT remedies (fix the provider vs start a
// worker).
func TestWorkerLivenessRead_UnavailableIsNotAbsent(t *testing.T) {
	base := time.Date(2026, 10, 2, 20, 58, 5, 0, time.UTC)

	noClient := newLivenessReadTool(t, nil, consumerliveness.Policy{
		StaleAfter: 50 * time.Millisecond,
		Now:        func() time.Time { return base },
	})
	if got := readWorkerLiveness(t, noClient); got.State != consumerliveness.StateUnavailable || got.Provider != "none configured" {
		t.Errorf("no client: state/provider = %q/%q, want %q/%q",
			got.State, got.Provider, consumerliveness.StateUnavailable, "none configured")
	}

	errored := newLivenessReadTool(t, &fakeConsumerLiveness{err: errors.New("boom")}, consumerliveness.Policy{
		StaleAfter: 50 * time.Millisecond,
		Now:        func() time.Time { return base },
	})
	got := readWorkerLiveness(t, errored)
	if got.State != consumerliveness.StateUnavailable {
		t.Errorf("provider error: state = %q, want %q (NOT %q)",
			got.State, consumerliveness.StateUnavailable, consumerliveness.StateAbsent)
	}
	if got.Provider != "test-provider" {
		t.Errorf("provider error: provider = %q, want the failing provider named", got.Provider)
	}
}

// TestWorkerLivenessRead_GateAgreement is the assertion that would fail if the
// read ever consulted the runtime registry (a PID check) instead of the pulse:
// for every state, `dispatch_admitted` must equal whether redispatch succeeds on
// the same inputs, and a refused state's `detail` must be the cause the gate's
// own refusal names. Both sides share one fixed-clock policy, so the stale age
// in the two texts is computed from the same instant.
func TestWorkerLivenessRead_GateAgreement(t *testing.T) {
	now := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	policy := consumerliveness.Policy{Now: func() time.Time { return now }}
	tests := []struct {
		name     string
		root     string
		liveness consumerliveness.Client
	}{
		{"live", livenessReadRoot, &fakeConsumerLiveness{found: true, lastSeen: now.Add(-time.Minute)}},
		{"stale", livenessReadRoot, &fakeConsumerLiveness{found: true, lastSeen: now.Add(-11 * time.Minute)}},
		{"absent", livenessReadRoot, &fakeConsumerLiveness{found: false}},
		{"unavailable-read-error", livenessReadRoot, &fakeConsumerLiveness{err: errors.New("boom")}},
		{"unavailable-no-client", livenessReadRoot, nil},
		{"unavailable-no-root", "", &fakeConsumerLiveness{found: true, lastSeen: now}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := tt.root
			if root != "" {
				root = t.TempDir()
			}
			readTool := mcp.NewWorkerToolWithDeps(nil, mcp.DaemonToolDeps{}, consumerliveness.NewReader(root, tt.liveness, policy, nil))
			report := readWorkerLiveness(t, readTool)

			h := newRedispatchHarnessWithPolicy(t, tt.liveness, root, policy)
			gate := h.callRedispatch()

			if report.DispatchAdmitted == gate.IsError {
				t.Errorf("read state %q says dispatch_admitted=%v but the gate refused=%v; the two must agree",
					report.State, report.DispatchAdmitted, gate.IsError)
			}
			if !gate.IsError {
				return
			}
			if report.Detail == "" {
				t.Fatalf("read state %q refused by the gate but reports no detail", report.State)
			}
			if text := daemonResultText(t, gate); !strings.Contains(text, report.Detail) {
				t.Errorf("read detail %q is not the cause the gate names: %s", report.Detail, text)
			}
		})
	}
}

// TestWorkerLivenessRead_IgnoresProjectRootArgument asserts the read cannot be
// pointed at a different project than the gate: the root is the daemon's own,
// so a caller-supplied project_root is ignored.
func TestWorkerLivenessRead_IgnoresProjectRootArgument(t *testing.T) {
	liveness := &fakeConsumerLiveness{found: true, lastSeen: time.Now()}
	tool := newLivenessReadTool(t, liveness, consumerliveness.Policy{})

	res := callDaemonTool(t, tool, map[string]any{
		"action": "liveness", "project_root": "/somewhere/else",
	})
	if res.IsError {
		t.Fatalf("worker_liveness returned an error result: %s", daemonResultText(t, res))
	}
	if liveness.askedFor != livenessReadRoot {
		t.Errorf("read asked about %q, want the daemon's own root %q", liveness.askedFor, livenessReadRoot)
	}
}

// TestWorkerLivenessRead_PolicyBoundary pins AC2's injectable threshold exactly:
// a pulse AT the threshold is live and one nanosecond past is stale, with no
// wall-clock waiting.
func TestWorkerLivenessRead_PolicyBoundary(t *testing.T) {
	base := time.Date(2026, 10, 2, 20, 58, 5, 0, time.UTC)

	atThreshold := newLivenessReadTool(t, &fakeConsumerLiveness{found: true, lastSeen: base.Add(-50 * time.Millisecond)}, consumerliveness.Policy{
		StaleAfter: 50 * time.Millisecond,
		Now:        func() time.Time { return base },
	})
	if got := readWorkerLiveness(t, atThreshold); got.State != consumerliveness.StateLive {
		t.Errorf("a pulse exactly at the threshold reads %q; want live (strict >)", got.State)
	}

	pastThreshold := newLivenessReadTool(t, &fakeConsumerLiveness{found: true, lastSeen: base.Add(-50*time.Millisecond - time.Nanosecond)}, consumerliveness.Policy{
		StaleAfter: 50 * time.Millisecond,
		Now:        func() time.Time { return base },
	})
	if got := readWorkerLiveness(t, pastThreshold); got.State != consumerliveness.StateStale {
		t.Errorf("a pulse one nanosecond past the threshold reads %q; want stale", got.State)
	}
}

// TestWorkerLivenessRead_ActionRegistered asserts the worker tool advertises and
// routes the new action (an unregistered action would answer "unknown action").
func TestWorkerLivenessRead_ActionRegistered(t *testing.T) {
	def := mcp.NewWorkerTool().Definition()
	schemaJSON, err := json.Marshal(def.InputSchema)
	if err != nil {
		t.Fatalf("marshal worker tool schema: %v", err)
	}
	if !strings.Contains(string(schemaJSON), "\"liveness\"") {
		t.Errorf("worker tool schema does not advertise liveness: %s", schemaJSON)
	}

	tool := newLivenessReadTool(t, &fakeConsumerLiveness{found: false}, consumerliveness.Policy{})
	res := callDaemonTool(t, tool, map[string]any{"action": "liveness"})
	if res.IsError && strings.Contains(daemonResultText(t, res), "unknown action") {
		t.Errorf("worker_liveness is not routed by Handle: %s", daemonResultText(t, res))
	}
}
