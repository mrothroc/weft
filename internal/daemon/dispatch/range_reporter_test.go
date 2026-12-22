//go:build unix

package dispatch_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

type entryRefusalDispositionWitness struct {
	executor.EventSink
	recorded bool
}

func (w *entryRefusalDispositionWitness) Deliver(ctx context.Context, event executor.RunEvent) (executor.EventReceipt, error) {
	receipt, err := w.EventSink.Deliver(ctx, event)
	if err != nil || event.Kind != "workspace_disposition" {
		return receipt, err
	}
	var disposition struct {
		Workspace *executor.Workspace
		Value     string
	}
	if err := json.Unmarshal(event.Payload, &disposition); err != nil {
		return receipt, err
	}
	if disposition.Workspace == nil {
		return receipt, errors.New("missing workspace in disposition event")
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(disposition.Workspace.RootDir), "record.json"))
	if err != nil {
		return receipt, err
	}
	var record executor.WorktreeRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		return receipt, err
	}
	w.recorded = disposition.Value == executor.WorktreeCleanupReady && record.RecoveryDisposition == disposition.Value
	return receipt, nil
}

func TestAdhocEntryRefusalRecordsDispositionAndReleasesGrant(t *testing.T) {
	assertSnapshotTestSourceUnchanged(t)
	deps, engine, policy := rangedFixture(t, fullRangeBaselineWorkflow, &fullRangeBaselineGates{})
	policy.stateErr = errors.New("fixture refused entry")
	witness := &entryRefusalDispositionWitness{}
	deps.Adhoc.WrapSink = func(base executor.EventSink) executor.EventSink {
		witness.EventSink = base
		return witness
	}
	out, err := dispatch.NewService(deps).Dispatch(t.Context(), dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{TaskID: "item", Executor: "fixture", Workflow: "opaque-baseline"}})
	var refusal *executor.ProgressReportError
	if !errors.As(err, &refusal) || !strings.Contains(refusal.Error(), policy.stateErr.Error()) ||
		out.Observation == nil || !out.Observation.Terminal.Confirmed || out.Observation.Terminal.Kind != executor.TerminalReportFail ||
		len(engine.roots) != 0 || !reflect.DeepEqual(policy.calls, []string{"reserve", "activate", "state", "fail", "release"}) || !witness.recorded {
		t.Fatalf("entry refusal settlement: launches=%d calls=%v disposition=%t observation=%+v err=%v", len(engine.roots), policy.calls, witness.recorded, out.Observation, err)
	}
	if name, code := dispatch.ClassifyOutcome(out, err); name != "refused" || code != 2 {
		t.Fatalf("entry refusal = %s/%d", name, code)
	}
	layout, err := deps.Adhoc.RuntimeInputs.Layout()
	if err != nil {
		t.Fatal(err)
	}
	terminal, err := dispatch.ReadRunOutcome(layout, policy.root, policy.root, out.RunID, func(*os.File) (bool, error) {
		t.Fatal("settled run unexpectedly busy")
		return false, nil
	})
	if err != nil || terminal == nil || terminal.Outcome != "refused" || terminal.Code != 2 || terminal.Kind != executor.TerminalReportFail || terminal.Provider != "confirmed" || terminal.Diagnostic == nil || terminal.Diagnostic.Message != policy.stateErr.Error() {
		t.Fatalf("stored state refusal = %+v, %v", terminal, err)
	}
	raw, err := json.Marshal(out)
	ref := fixtureGit(t, policy.root, "for-each-ref", "--format=%(refname)", "refs/heads/weft/lease")
	if err != nil || ref == "" || !strings.Contains(string(raw), `"reason":"unmoved_branch_no_engine_launch"`) {
		t.Fatalf("pre-entry refusal must disclose why its lease ref survives: ref=%q / %v", ref, err)
	}
	db, err := sql.Open("sqlite", filepath.Join(policy.root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	assertAdhocGrantReleased(t, db, out.RunID)
}

func TestAdhocRangeStopsAtEndBeforeEndWork(t *testing.T) {
	gates := &fullRangeBaselineGates{}
	deps, engine, policy := rangedFixture(t, fullRangeBaselineWorkflow, gates)
	input := dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{TaskID: "item", Executor: "fixture", Workflow: "opaque-baseline"}, StageRange: &worker.WorkflowRange{Entry: "alpha", End: "beta"}}
	out, err := dispatch.NewService(deps).Dispatch(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	if got, code := dispatch.ClassifyOutcome(out, err); got != "range_completed" || code != 0 {
		t.Fatalf("outcome=%s/%d want range_completed/0", got, code)
	}
	if len(engine.roots) != 1 || !reflect.DeepEqual(gates.calls, []string{"baseline_alpha", "baseline_aux"}) || policy.current != "beta" {
		t.Fatalf("roots=%v gates=%v state=%s", engine.roots, gates.calls, policy.current)
	}
	if slices.Contains(policy.calls, "complete") {
		t.Fatal("range completed full provider task")
	}
	var states []string
	terminals := 0
	for _, r := range out.Observation.Events {
		if r.Event == nil {
			continue
		}
		switch r.Event.Kind {
		case "state_ack":
			var e executor.TerminalEntry
			if err = json.Unmarshal(r.Event.Payload, &e); err != nil {
				t.Fatal(err)
			}
			states = append(states, e.State)
		case "terminal_outcome":
			terminals++
		}
	}
	if !reflect.DeepEqual(states, []string{"alpha", "beta"}) || terminals != 1 {
		t.Fatalf("states=%v terminals=%d", states, terminals)
	}
	db, err := sql.Open("sqlite", policy.root+"/.weft/daemon.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var raw []byte
	if err = db.QueryRow(`SELECT handoff_json FROM run_states WHERE run_id=?`, out.RunID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var h struct {
		Entry, End, Phase string
		Revision          uint64
	}
	if err = json.Unmarshal(raw, &h); err != nil {
		t.Fatal(err)
	}
	if h.Entry != "alpha" || h.End != "beta" || h.Phase != "ready" || h.Revision == 0 {
		t.Fatalf("handoff=%s", raw)
	}
	var live int
	if err = db.QueryRow(`SELECT count(*) FROM adhoc_task_bindings WHERE phase<>'closed'`).Scan(&live); err != nil || live != 0 {
		t.Fatalf("binding not released: %d %v", live, err)
	}
}
func TestAdhocRangeGateRefusalParity(t *testing.T) {
	yaml := strings.Replace(fullRangeBaselineWorkflow, "gate: baseline_alpha, auto: true", "gate: baseline_alpha, auto: true, on_unavailable: fail", 1)
	for _, ranged := range []bool{false, true} {
		t.Run(map[bool]string{false: "full", true: "range"}[ranged], func(t *testing.T) {
			gates := &refusingRangeGate{}
			deps, engine, _ := rangedFixture(t, yaml, gates)
			input := dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{TaskID: "item", Executor: "fixture", Workflow: "opaque-baseline"}}
			if ranged {
				input.StageRange = &worker.WorkflowRange{Entry: "alpha", End: "beta"}
			}
			out, err := dispatch.NewService(deps).Dispatch(t.Context(), input)
			if got, code := dispatch.ClassifyOutcome(out, err); got != "gate_refused" || code != 1 {
				t.Fatalf("outcome=%s/%d want gate_refused/1, err=%v", got, code, err)
			}
			if len(engine.roots) != 1 || !reflect.DeepEqual(gates.calls, []string{"baseline_alpha"}) {
				t.Fatalf("engine=%d gates=%v", len(engine.roots), gates.calls)
			}
		})
	}
}
func TestAdhocRangeReleaseFailureCannotClaimSuccess(t *testing.T) {
	deps, _, policy := rangedFixture(t, fullRangeBaselineWorkflow, &fullRangeBaselineGates{})
	policy.releaseErr = errors.New("release receipt unavailable")
	out, err := dispatch.NewService(deps).Dispatch(t.Context(), dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{TaskID: "item", Executor: "fixture", Workflow: "opaque-baseline"}, StageRange: &worker.WorkflowRange{Entry: "alpha", End: "beta"}})
	if err == nil || !strings.Contains(err.Error(), "release receipt unavailable") {
		t.Fatalf("lost settlement error: %v", err)
	}
	if got, _ := dispatch.ClassifyOutcome(out, err); got == "range_completed" || got == "completed" {
		t.Fatal("false success", got)
	}
}

type unavailableRangeStateSink struct{ executor.EventSink }

func (s unavailableRangeStateSink) Deliver(ctx context.Context, event executor.RunEvent) (executor.EventReceipt, error) {
	if event.Kind == "run_state_mutation" {
		return executor.EventReceipt{}, errors.New("run-state persistence unavailable")
	}
	return s.EventSink.Deliver(ctx, event)
}
func TestAdhocRangeRunStateFailureStopsBeforeEngine(t *testing.T) {
	deps, engine, _ := rangedFixture(t, fullRangeBaselineWorkflow, &fullRangeBaselineGates{})
	deps.Adhoc.WrapSink = func(s executor.EventSink) executor.EventSink { return unavailableRangeStateSink{s} }
	out, err := dispatch.NewService(deps).Dispatch(t.Context(), dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{TaskID: "item", Executor: "fixture", Workflow: "opaque-baseline"}, StageRange: &worker.WorkflowRange{Entry: "alpha", End: "beta"}})
	if got, code := dispatch.ClassifyOutcome(out, err); got != "recovery_required" || code != 7 {
		t.Fatalf("unacknowledged required state: outcome=%s/%d err=%v", got, code, err)
	}
	if len(engine.roots) != 0 || out.Observation.Terminal.Attempted {
		t.Fatal("effects followed refused run-state initialization")
	}
}

type changedRangeBindingSink struct {
	executor.EventSink
	path string
}

func (s changedRangeBindingSink) Deliver(ctx context.Context, event executor.RunEvent) (executor.EventReceipt, error) {
	receipt, err := s.EventSink.Deliver(ctx, event)
	if err != nil || event.Kind != "state_ack" {
		return receipt, err
	}
	var entry executor.TerminalEntry
	if err = json.Unmarshal(event.Payload, &entry); err != nil {
		return receipt, err
	}
	if entry.State != "beta" {
		return receipt, nil
	}
	db, err := sql.Open("sqlite", s.path)
	if err != nil {
		return receipt, err
	}
	defer func() { _ = db.Close() }()
	_, err = db.ExecContext(ctx, `UPDATE adhoc_task_bindings SET actor_id='changed-after-entry' WHERE phase='active'`)
	return receipt, err
}
func TestAdhocRangeRechecksTaskBindingAtSeal(t *testing.T) {
	deps, _, policy := rangedFixture(t, fullRangeBaselineWorkflow, &fullRangeBaselineGates{})
	deps.Adhoc.WrapSink = func(s executor.EventSink) executor.EventSink {
		return changedRangeBindingSink{s, filepath.Join(policy.root, ".weft", "daemon.db")}
	}
	out, err := dispatch.NewService(deps).Dispatch(t.Context(), dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{TaskID: "item", Executor: "fixture", Workflow: "opaque-baseline"}, StageRange: &worker.WorkflowRange{Entry: "alpha", End: "beta"}})
	if err == nil || out.Observation == nil || out.Observation.Terminal.Confirmed {
		t.Fatalf("changed binding sealed completion: err=%v", err)
	}
	db, openErr := sql.Open("sqlite", filepath.Join(policy.root, ".weft", "daemon.db"))
	if openErr != nil {
		t.Fatal(openErr)
	}
	defer func() { _ = db.Close() }()
	var count int
	if err = db.QueryRow(`SELECT count(*) FROM run_states WHERE handoff_json IS NOT NULL`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("foreign binding left a seal: %d %v", count, err)
	}
}
func TestAdhocRangeCompletionCarriesConfirmedResult(t *testing.T) {
	deps, _, _ := rangedFixture(t, fullRangeBaselineWorkflow, &fullRangeBaselineGates{})
	out, err := dispatch.NewService(deps).Dispatch(t.Context(), dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{TaskID: "item", Executor: "fixture", Workflow: "opaque-baseline"}, StageRange: &worker.WorkflowRange{Entry: "alpha", End: "beta"}})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(out.RangeCompletion)
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct{ Result *dispatch.ResultReference }
	if err = json.Unmarshal(raw, &evidence); err != nil {
		t.Fatal(err)
	}
	if evidence.Result == nil || *evidence.Result != *out.Result {
		t.Fatalf("completion lacks confirmed result: %s", raw)
	}
	forged := out
	forged.RangeCompletion = &dispatch.RangeCompletion{Entry: "alpha", End: "beta"}
	if got, _ := dispatch.ClassifyOutcome(forged, nil); got == "range_completed" {
		t.Fatal("public range label forged certification")
	}
}

type rangeSettlementFaultSink struct {
	executor.EventSink
	path, fault string
}

func (s rangeSettlementFaultSink) Deliver(ctx context.Context, event executor.RunEvent) (executor.EventReceipt, error) {
	receipt, err := s.EventSink.Deliver(ctx, event)
	if err != nil || event.Kind != "state_ack" {
		return receipt, err
	}
	var entry executor.TerminalEntry
	if err = json.Unmarshal(event.Payload, &entry); err != nil {
		return receipt, err
	}
	if entry.State != "beta" {
		return receipt, nil
	}
	db, err := sql.Open("sqlite", s.path)
	if err != nil {
		return receipt, err
	}
	defer func() { _ = db.Close() }()
	statement := `CREATE TRIGGER refuse_range_settlement BEFORE UPDATE OF handoff_json ON run_states WHEN NEW.handoff_json IS NOT NULL BEGIN SELECT RAISE(ABORT,'terminal seal refused'); END`
	if s.fault == "ready" {
		statement = `CREATE TRIGGER refuse_range_settlement BEFORE UPDATE OF handoff_json ON run_states WHEN json_extract(NEW.handoff_json,'$.Phase')='ready' BEGIN SELECT RAISE(ABORT,'ready acknowledgment refused'); END`
	}
	_, err = db.ExecContext(ctx, statement)
	return receipt, err
}
func TestAdhocRangeSettlementFailuresHoldHandoff(t *testing.T) {
	for _, fault := range []string{"seal", "release", "ready"} {
		t.Run(fault, func(t *testing.T) {
			deps, _, policy := rangedFixture(t, fullRangeBaselineWorkflow, &fullRangeBaselineGates{})
			if fault == "release" {
				policy.releaseErr = errors.New("release refused")
			} else {
				deps.Adhoc.WrapSink = func(s executor.EventSink) executor.EventSink {
					return rangeSettlementFaultSink{s, filepath.Join(policy.root, ".weft", "daemon.db"), fault}
				}
			}
			out, err := dispatch.NewService(deps).Dispatch(t.Context(), dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{TaskID: "item", Executor: "fixture", Workflow: "opaque-baseline"}, StageRange: &worker.WorkflowRange{Entry: "alpha", End: "beta"}})
			if err == nil || out.RangeCompletion != nil {
				t.Fatalf("unacknowledged settlement produced success: %+v %v", out, err)
			}
			if got, _ := dispatch.ClassifyOutcome(out, err); got == "range_completed" || got == "completed" {
				t.Fatal("optimistic settlement", got)
			}
			if got, code := dispatch.ClassifyOutcome(out, err); fault == "ready" && (got != "recovery_required" || code != 7) {
				t.Fatalf("ready acknowledgment uncertainty=%s/%d want recovery_required/7", got, code)
			}
			db, openErr := sql.Open("sqlite", filepath.Join(policy.root, ".weft", "daemon.db"))
			if openErr != nil {
				t.Fatal(openErr)
			}
			defer func() { _ = db.Close() }()
			var eligible, confirmed int
			if err = db.QueryRow(`SELECT count(*) FROM run_states WHERE json_extract(handoff_json,'$.Phase')='ready'`).Scan(&eligible); err != nil || eligible != 0 {
				t.Fatal("unconfirmed handoff eligible", eligible, err)
			}
			if err = db.QueryRow(`SELECT count(*) FROM adhoc_operations WHERE kind='complete' AND state='confirmed'`).Scan(&confirmed); err != nil {
				t.Fatal(err)
			}
			if fault == "seal" && confirmed != 0 {
				t.Fatal("terminal receipt survived failed seal")
			}
			if fault != "seal" && confirmed != 1 {
				t.Fatal("confirmed terminal lost on settlement failure")
			}
		})
	}
}
