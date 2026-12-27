//go:build unix

package dispatch_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/adhoctest"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

const scopeRefusalKind = "adhoc_task_scope_unavailable"

func scopeRefusalFixture(t *testing.T, refuse func(call int) bool) (dispatch.Deps, *adhoctest.Engine, *adhoctest.RangeTaskPolicy, *int) {
	t.Helper()
	deps, engine, policy := adhoctest.Ranged(t, adhoctest.BaselineWorkflow, &adhoctest.BaselineGates{})
	base := deps.Adhoc.TaskCall
	scopeCalls := new(int)
	deps.Adhoc.TaskCall = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method == daemonproto.MethodTaskAdhocScope {
			*scopeCalls++
			if refuse(*scopeCalls) {
				return daemonproto.DecodeDaemonResponse(method, &transport.Response{Error: &transport.ProtocolError{
					Code: transport.ProtocolCodeConflict, Message: "scope unavailable", Details: map[string]any{"error_kind": scopeRefusalKind},
				}})
			}
		}
		return base(ctx, method, raw)
	}
	return deps, engine, policy, scopeCalls
}

func taskInput() dispatch.DispatchInput {
	return dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{TaskID: "item", Executor: "fixture", Workflow: "opaque-baseline"}}
}

func retainedTaskBindings(t *testing.T, deps dispatch.Deps, root string) []adhoclease.BindingRecoveryEntry {
	t.Helper()
	layout, err := deps.Adhoc.RuntimeInputs.Layout()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := admissionstore.New(filepath.Join(root, ".weft", "daemon.db")).ExistingAdhocConfig(t.Context(), layout, deps.Adhoc.RuntimeInputs)
	if err != nil {
		t.Fatal(err)
	}
	issuer, err := adhoclease.OpenExistingIssuer(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = issuer.Close() }()
	rows, err := issuer.RetainedBindings(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestAdhocScopeRefusalLeavesNoRetainedBinding(t *testing.T) {
	deps, engine, policy, scopeCalls := scopeRefusalFixture(t, func(int) bool { return true })
	out, err := dispatch.NewService(deps).Dispatch(t.Context(), taskInput())
	if err == nil {
		t.Fatal("dispatch succeeded despite scope refusal")
	}
	if got := dispatch.DiagnoseAdhoc(out, err); got == nil || got.ErrorKind != scopeRefusalKind {
		t.Fatalf("lost provider scope refusal diagnostic: %+v err=%v", got, err)
	}
	if len(policy.Calls) != 0 || len(engine.Roots()) != 0 {
		t.Fatalf("scope refusal caused effects: calls=%v launches=%d", policy.Calls, len(engine.Roots()))
	}
	if *scopeCalls == 0 {
		t.Fatal("scope lookup was never called")
	}
	if rows := retainedTaskBindings(t, deps, policy.Root); len(rows) != 0 {
		t.Fatalf("scope refusal retained bindings: %+v", rows)
	}
	db, err := sql.Open("sqlite", filepath.Join(policy.Root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var bindings, refs, drains int
	if err = db.QueryRow(`SELECT (SELECT count(*) FROM adhoc_task_bindings),(SELECT count(*) FROM adhoc_issued_references),(SELECT count(*) FROM adhoc_execution_drains)`).Scan(&bindings, &refs, &drains); err != nil {
		t.Fatal(err)
	}
	if bindings != 0 || refs != 0 || drains != 0 {
		t.Fatalf("scope refusal persisted bindings=%d refs=%d drains=%d", bindings, refs, drains)
	}
}

func TestAdhocScopeRefusalAfterPrecheckSettlesUnissuedBinding(t *testing.T) {
	// First lookup is the dispatch precheck; the second is the coordinator's
	// scoped reservation. Refusing only the second proves the same-command
	// settlement without relying on the precheck.
	deps, engine, policy, scopeCalls := scopeRefusalFixture(t, func(call int) bool { return call == 2 })
	out, err := dispatch.NewService(deps).Dispatch(t.Context(), taskInput())
	if err == nil {
		t.Fatal("dispatch succeeded despite scope refusal")
	}
	if *scopeCalls != 2 {
		t.Fatalf("scope calls=%d, want precheck plus reservation lookup", *scopeCalls)
	}
	if len(policy.Calls) != 0 || len(engine.Roots()) != 0 {
		t.Fatalf("scope refusal caused effects: calls=%v launches=%d", policy.Calls, len(engine.Roots()))
	}
	if out.BindingSettlement == nil {
		t.Fatalf("refusal outcome lost binding settlement receipt: %+v", out)
	}
	if out.BindingSettlement.Settlement != "never-reserved" || out.BindingSettlement.Receipt.OperationID == "" ||
		out.BindingSettlement.Receipt.Kind != "binding_settlement" || out.BindingSettlement.Receipt.RunID != out.RunID {
		t.Fatalf("invalid binding settlement receipt: %+v", out.BindingSettlement)
	}
	if rows := retainedTaskBindings(t, deps, policy.Root); len(rows) != 0 {
		t.Fatalf("refused dispatch retained bindings: %+v", rows)
	}
	db, err := sql.Open("sqlite", filepath.Join(policy.Root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var phase, grantState string
	var absent bool
	var bindings, refs, drains, receipts int
	if err = db.QueryRow(`SELECT b.phase,g.state,x.guard_absent,
(SELECT count(*) FROM adhoc_task_bindings),(SELECT count(*) FROM adhoc_issued_references),(SELECT count(*) FROM adhoc_execution_drains),(SELECT count(*) FROM adhoc_operations WHERE operation_id=? AND kind='binding_settlement' AND state='confirmed' AND receipt IS NOT NULL)
FROM adhoc_task_bindings b JOIN adhoc_grants g USING(lease_token) JOIN adhoc_binding_epochs x USING(binding_id)`, out.BindingSettlement.Receipt.OperationID).Scan(&phase, &grantState, &absent, &bindings, &refs, &drains, &receipts); err != nil {
		t.Fatal(err)
	}
	if phase != "closed" || grantState != "revoked" || !absent || bindings != 1 || refs != 0 || drains != 0 || receipts != 1 {
		t.Fatalf("binding not closed after refusal: phase=%s grant=%s absent=%t bindings=%d refs=%d drains=%d receipts=%d", phase, grantState, absent, bindings, refs, drains, receipts)
	}
}

func TestAdhocDispatchAdmittedAfterScopeMinted(t *testing.T) {
	available := false
	deps, engine, policy, _ := scopeRefusalFixture(t, func(int) bool { return !available })
	service := dispatch.NewService(deps)
	if _, err := service.Dispatch(t.Context(), taskInput()); err == nil {
		t.Fatal("dispatch succeeded before scope was minted")
	}
	if len(policy.Calls) != 0 || len(engine.Roots()) != 0 {
		t.Fatalf("refused dispatch caused effects: calls=%v launches=%d", policy.Calls, len(engine.Roots()))
	}
	if rows := retainedTaskBindings(t, deps, policy.Root); len(rows) != 0 {
		t.Fatalf("scope refusal retained bindings: %+v", rows)
	}
	available = true
	out, err := service.Dispatch(t.Context(), taskInput())
	if err != nil {
		t.Fatalf("dispatch after scope mint failed: %v", err)
	}
	if outcome, code := dispatch.ClassifyOutcome(out, err); code != 0 || outcome != "completed" {
		t.Fatalf("dispatch after scope mint: outcome=%s code=%d", outcome, code)
	}
	if len(engine.Roots()) == 0 || len(policy.Calls) == 0 {
		t.Fatalf("dispatch after scope mint did not run: calls=%v launches=%d", policy.Calls, len(engine.Roots()))
	}
}
