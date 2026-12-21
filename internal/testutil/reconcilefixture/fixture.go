// Package reconcilefixture creates source evidence using the journal and guarded writer.
package reconcilefixture

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/result"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/runstate"
)

const Flow = `process: {name: flow}
initial: cold
states:
  - {name: cold, executor_action: run}
  - {name: ready, terminal: true, terminal_kind: success}
transitions:
  - {from: cold, to: [ready]}
gates: {shape: {}, survey: {}, seal: {}}
gate_bindings:
  - {transition: {from: cold, to: ready}, gate: shape}
  - {transition: {from: cold, to: ready}, gate: survey}
  - {transition: {from: cold, to: ready}, gate: seal}
`
const Owner = "reconcile-fixture"

var Digest = fmt.Sprintf("%x", sha256.Sum256([]byte(Flow)))

func Admit(t *testing.T, journal *admissionstore.Store, id, placement string) executor.RunAdmission {
	t.Helper()
	w := &executor.WorkflowSpec{ProcessYAML: Flow, ProcessName: "flow", StartState: "cold"}
	raw, err := json.Marshal(map[string]any{"Request": dispatch.EnqueueRequest{TaskID: "7", RequiredEngine: "fixture", Workflow: w}, "Input": dispatch.DispatchInput{Placement: placement, EnqueueInput: dispatch.EnqueueInput{TaskID: "7", Executor: "fixture"}}, "Workflow": w})
	if err != nil {
		t.Fatal(err)
	}
	rec, _, err := journal.Resolve(t.Context(), admissionstore.Candidate{Scope: "host", Kind: "enqueue", Key: id, Digest: "digest", Placement: placement, FrozenRequest: raw}, func() string { return id })
	if err != nil {
		t.Fatal(err)
	}
	a, err := journal.Stamp(t.Context(), rec, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func Pool(t *testing.T, journal *admissionstore.Store, root, id, phase string) daemonproto.RunExpectation {
	t.Helper()
	a := Admit(t, journal, id, "pool")
	run := executor.RunBinding{RunID: id, Attempt: 1, Placement: "pool", DispatchedAt: a.DispatchedAt, Lease: executor.LeaseRef{Token: "private-token", Generation: "1"}}
	c := executor.RunStateContext{ScopeID: root, Subject: executor.RunStateSubject{Owner: Owner, Store: "store", TaskRef: "7"}, AuthorRef: "author", Workflow: executor.RunStateWorkflow{Name: "flow", Version: "1", SHA256: Digest}, ExecutionID: "execution", Run: run}
	w, err := runstate.NewWriter(runstate.New(filepath.Join(root, ".weft", "daemon.db")), c, executor.MutationAuthorityFunc(func(ctx context.Context, _ executor.RunStateOperation, commit executor.RunStateCommit) error {
		return commit(ctx, func(context.Context) error { return nil })
	}), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{Run: run, Lease: run.Lease, ExecutionID: c.ExecutionID, TaskID: "7"})
	apply := func(rev uint64, m executor.RunStateMutation) {
		if _, err := w.Apply(ctx, rev, m); err != nil {
			t.Fatal(err)
		}
	}
	apply(0, executor.RunStateMutation{Kind: "init"})
	apply(1, executor.RunStateMutation{Kind: "begin_visit", Stage: "cold", Anchor: "cold"})
	required := phase == "in_flight"
	v := daemonproto.RunExpectation{RunID: id, Placement: "pool", Phase: "in_flight", Authority: "journal", Mode: string(executor.ExecutionStaged), Attempt: 1, Generation: "1", ExecutionID: "execution", LeaseRequired: &required, PoolLease: "expired", Remedies: map[string]*result.Remedy{"lease_expired": {Command: "sample inspect " + id, RequiredAuthority: "operator"}, "run_parked": {Command: "sample answer " + id, RequiredAuthority: "operator"}}}
	switch phase {
	case "in_flight":
	case "settling":
		apply(2, executor.RunStateMutation{Kind: "prepare_terminal", Visit: 1, Termination: &executor.RunStateTermination{Kind: executor.TerminalReportFail, Reason: "interrupted"}})
		v.Phase, v.Settlement, v.PoolLease = "settling", "outstanding", ""
	case "parked":
		apply(2, executor.RunStateMutation{Kind: "complete_visit", Visit: 1, Output: executor.RunStateArtifact{Reference: "inline:output", Digest: "output", Content: "result"}})
		v.Phase, v.Settlement, v.PoolLease = "parked", "confirmed", ""
		v.Park = &daemonproto.ContinuationSource{Owner: Owner, Store: "store", TaskID: "7", Origin: "cold", Cursor: "cold", Fingerprint: Digest, Branch: "refs/heads/weft/lease/" + Digest[:32], Head: Digest[8:48], Evidence: executor.ParkEvidence{Version: 1, Mode: executor.ExecutionStaged, Placement: "pool", RunID: id, Attempt: 1, ExecutionID: "execution", Generation: "1", DefinitionSHA256: Digest, CommonSHA256: Digest, BaseCommit: Digest[:40]}}
	}
	return v
}
