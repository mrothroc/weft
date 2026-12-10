package daemoncontract_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

type flatVerdictGates struct {
	calls       int
	rejectFirst bool
	names       []string
}

func (g *flatVerdictGates) RunGates(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
	g.calls++
	g.names = names
	if g.rejectFirst && g.calls == 1 {
		// Only the first member ran. The audit must name the attempted set,
		// rather than inventing separate verdicts for its remaining members.
		return &gate.RunResult{GateFamilyName: "first", Accepted: false,
			Results:    []gate.GateResult{{GateName: "first", Passed: false}},
			Violations: []gate.Violation{{Type: "quality", Description: "repair before accepting"}},
		}, nil
	}
	return &gate.RunResult{Accepted: true}, nil
}

type flatVerdictRow struct {
	executor.GateEvaluationRecord
	ProgressID string `json:"progress_id"`
	LoggedAt   string `json:"logged_at"`
}

// Read every page through the same public action used by CLI and MCP clients.
func readFlatVerdicts(t *testing.T, h *servertest.WorkerHarness, task string) []flatVerdictRow {
	t.Helper()
	rows := make([]flatVerdictRow, 0)
	for offset := 0; ; offset++ {
		raw := servertest.MustResultBytes(t, doRequest(t, h.Writer, h.Reader, "tasks", "list_gate_evaluations", map[string]any{
			"task_id": task, "limit": 1, "offset": offset,
		}))
		var page struct {
			TaskID     string           `json:"task_id"`
			TotalCount int              `json:"total_count"`
			Rows       []flatVerdictRow `json:"gate_evaluations"`
			Pagination struct {
				HasMore bool `json:"has_more"`
			} `json:"pagination"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			t.Fatal(err)
		}
		if page.TaskID != task || page.Rows == nil || len(page.Rows) > 1 {
			t.Fatalf("invalid public audit page: %s", raw)
		}
		rows = append(rows, page.Rows...)
		if !page.Pagination.HasMore {
			if len(rows) != page.TotalCount {
				t.Fatalf("read %d rows, public total=%d", len(rows), page.TotalCount)
			}
			return rows
		}
		if len(page.Rows) == 0 || offset >= page.TotalCount {
			t.Fatalf("public pagination made no progress: %s", raw)
		}
	}
}

func TestRunnerRuntimeVerdictsPublicRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		names       []string
		rejectFirst bool
		outcomes    []string
	}{
		{"rejected_then_passed", []string{"first", "unattempted"}, true, []string{"rejected", "passed"}},
		{"passed", []string{"first", "second"}, false, []string{"passed"}},
		{"empty_roster", nil, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := servertest.NewWorkerHarness(t)
			registerTestWorker(h, t)
			// This is an embedder-supplied flat contract, admitted via the real
			// queue/lease path. Public flat dispatch currently supplies no gates;
			// this test does not claim a new public gate-contract producer.
			contract := executor.TaskContract{GateNames: tc.names, Model: "audit-model", RevisionBudget: 1}
			task := h.SeedTask(json.RawMessage(`{"prompt":"flat verdict audit"}`), contract, "claude", nil)
			var wire hostPluginWorkerLease
			if err := json.Unmarshal(servertest.MustResultBytes(t, h.Call(coreproto.MethodWorkerLease,
				coreproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})), &wire); err != nil {
				t.Fatal(err)
			}
			lease := wire.ToTaskLease()
			if lease.TaskID != task || lease.Workflow != nil || lease.RequiredEngine != "claude" || !reflect.DeepEqual(lease.Contract, contract) {
				t.Fatalf("flat lease was not hydrated: %+v", lease)
			}
			source := &workflowStateSource{h: h}
			engine := &progressTestEngine{}
			gates := &flatVerdictGates{rejectFirst: tc.rejectFirst}
			runtime := executor.NewRunnerRuntime(lease, progressTestWorkspace{h.Root}, engine, gates, source)
			if err := runtime.Run(context.Background()); err != nil {
				t.Fatal(err)
			}
			wantCalls := 1
			if tc.rejectFirst {
				wantCalls++
			}
			if gates.calls != wantCalls || engine.calls != wantCalls || source.completes != 1 || source.fails != 0 || len(source.states) != 0 || !reflect.DeepEqual(gates.names, tc.names) {
				t.Fatalf("unexpected flat execution: gates=%+v engine=%d source=%+v", gates, engine.calls, source)
			}
			rows := readFlatVerdicts(t, h, task)
			if len(rows) != len(tc.outcomes) {
				t.Fatalf("public runtime verdict rows=%d, want %d: %+v", len(rows), len(tc.outcomes), rows)
			}
			seenEvaluations, seenReceipts := map[string]bool{}, map[string]bool{}
			for i, row := range rows {
				if _, err := uuid.Parse(row.EvaluationID); err != nil || seenEvaluations[row.EvaluationID] {
					t.Fatalf("invalid/reused evaluation UUID: %+v", row)
				}
				seenEvaluations[row.EvaluationID] = true
				if row.ProgressID == "" || row.LoggedAt == "" || seenReceipts[row.ProgressID] {
					t.Fatalf("missing/reused durable receipt: %+v", row)
				}
				seenReceipts[row.ProgressID] = true
				if row.SchemaVersion != 1 || row.TaskID != task || row.Engine != "claude" || row.Model != "audit-model" || row.Attempt != i+1 || row.GateName != strings.Join(tc.names, ",") || row.FromState != "gate" || row.ToState != "accept" {
					t.Fatalf("public runtime attribution mismatch: %+v", row)
				}
				if row.Outcome != tc.outcomes[i] || row.Passed != (tc.outcomes[i] == "passed") || row.PolicyAction != "none" || row.Diagnostic != "" || row.ErrorClass != "" || row.UnavailabilityClass != "" || row.UnavailableReason != "" {
					t.Fatalf("public runtime verdict mismatch: %+v", row)
				}
				if row.Outcome == "rejected" {
					want := []gate.Violation{{Type: "quality", Description: "repair before accepting"}}
					if !reflect.DeepEqual(row.Violations, want) {
						t.Fatalf("rejected evidence lost: %+v", row)
					}
				} else if len(row.Violations) != 0 {
					t.Fatalf("passing verdict gained violations: %+v", row)
				}
			}
			if again := readFlatVerdicts(t, h, task); !reflect.DeepEqual(again, rows) {
				t.Fatalf("read changed runtime audit: %+v -> %+v", rows, again)
			}
			other := h.SeedTask(json.RawMessage(`{}`), contract, "claude", nil)
			if leaked := readFlatVerdicts(t, h, other); len(leaked) != 0 {
				t.Fatalf("runtime audits leaked to another task: %+v", leaked)
			}
		})
	}
}
