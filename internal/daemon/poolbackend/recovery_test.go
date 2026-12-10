package poolbackend

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	coord "wefthq.dev/weft/core/plugin/poolcoordproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/poolstore"
)

func TestRecoverPendingIntents(t *testing.T) {
	ctx := t.Context()
	store, _, now, root := workerFixture(t)
	authority, epoch, err := store.Authority(ctx)
	if err != nil {
		t.Fatal(err)
	}
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	c := Coordination{Scope: coord.PoolScope{ProjectRoot: root, Provider: "fixture",
		ProviderNamespace: "namespace", StoreID: "store", AuthorityID: authority, AuthorityEpoch: epoch},
		KeyID: "recovery-fixture", Key: private}
	type intent struct {
		run     poolstore.Run
		record  poolstore.OperationRecord
		receipt coord.PoolReceipt
		cancel  bool
		unknown bool
	}
	intents := make(map[string]intent)
	session := poolstore.WorkerSession{ProjectRoot: root, WorkerID: "recovery", SessionInstance: "original-session"}
	if err := store.Register(ctx, poolstore.Registration{WorkerSession: session, Target: "local", Engines: []string{"engine"}, Capacity: 3}); err != nil {
		t.Fatal(err)
	}
	// Route a sibling only to the probe worker so any lease proves a fence breach.
	sibling, err := store.BeginAdmission(ctx, poolstore.EnqueueRequest{
		RunID: "sibling", AdmissionKey: "sibling", AdmissionDigest: "sibling-digest",
		DispatchedAt: *now, Target: "probe", RequiredEngine: "engine", TaskRef: "task/unknown", Request: []byte("{}"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.PublishAdmission(ctx, sibling.AdmissionRef()); err != nil {
		t.Fatal(err)
	}
	probe := poolstore.WorkerSession{ProjectRoot: root, WorkerID: "probe", SessionInstance: "probe-session"}
	if err := store.Register(ctx, poolstore.Registration{WorkerSession: probe, Target: "probe", Engines: []string{"engine"}, Capacity: 1}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"applied", "absent", "unknown"} {
		run := dispatchFixture(t, store, *now, name, "task/"+name)
		offer, err := store.AcquireNext(ctx, poolstore.AcquireNextRequest{WorkerSession: session, OperationKey: name, TTL: fixtureTTL})
		if err != nil || offer.Run.RowKey != run.RowKey {
			t.Fatalf("acquire original %s offer: %v", name, err)
		}
		ref := c.ref(run, "original/"+name, grantRef(offer), coord.KindLock, "lock")
		ref.TaskRevision = timefmt.Format(*now)
		execution := offer.ExecutionRef(root)
		req, err := operationRequest(coord.PoolCommand{Ref: ref, Lock: &coord.LockCommand{}}, &execution, offer.Grant.ExpiresAt)
		if err != nil {
			t.Fatal(err)
		}
		record, err := store.BeginExecutionEffect(ctx, req, 0, false)
		if err != nil || record.Result.State != poolstore.OperationPending {
			t.Fatalf("freeze %s intent: state=%q err=%v", name, record.Result.State, err)
		}
		cmd, err := commandFrom(record)
		if err != nil {
			t.Fatal(err)
		}
		ref = cmd.Ref
		receipt := coord.PoolReceipt{Ref: ref, Disposition: coord.Cancelled}
		if name == "applied" {
			receipt.Disposition = coord.Applied
			receipt.ResultRevision = timefmt.Format(now.Add(time.Second))
			receipt.Result = &coord.PoolResult{Lock: &coord.PoolLockRef{
				RowKey: ref.RowKey, RunID: run.RunID, Grant: *ref.Grant, Receipt: ref.Receipt(),
			}}
		}
		intents[ref.OperationID] = intent{run, record, receipt, name == "absent", name == "unknown"}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(fixtureTTL)
	c.Store, err = poolstore.Open(ctx, root, func() time.Time { return *now })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Store.Close() })
	pending, err := c.Store.ListUnsettled(ctx)
	if err != nil || len(pending) != len(intents) {
		t.Fatalf("reopened intent scan: got %d, err=%v", len(pending), err)
	}

	lookups, cancellations := map[string]int{}, map[string]int{}
	offline := errors.New("provider reply unavailable")
	c.Invoke = func(_ context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method != coord.MethodPoolTaskInspect && method != coord.MethodPoolTaskCancel {
			t.Errorf("recovery sent %s, want an original-intent lookup or cancellation", method)
			return nil, errors.New("unexpected recovery verb")
		}
		req, err := coord.DecodeLookup(raw)
		if err != nil {
			t.Error(err)
			return nil, err
		}
		item, ok := intents[req.Ref.OperationID]
		if !ok || !reflect.DeepEqual(req.Ref, item.receipt.Ref) ||
			req.Witness.CoreDigest != item.record.Digest || req.Witness.AdmitUntil != item.record.Request.AdmitUntil {
			t.Error("recovery changed the original intent identity or admission deadline")
			return nil, errors.New("wrong recovery identity")
		}
		if err := coord.Verify(public, c.KeyID, method, c.Scope, req.Ref, req.Witness); err != nil {
			t.Error(err)
			return nil, err
		}
		receipt := item.receipt
		if method == coord.MethodPoolTaskInspect {
			lookups[req.Ref.OperationID]++
			if item.cancel && cancellations[req.Ref.OperationID] == 0 {
				receipt = coord.PoolReceipt{Ref: req.Ref, Disposition: coord.Absent}
			}
		} else {
			cancellations[req.Ref.OperationID]++
		}
		if item.unknown {
			return nil, offline
		}
		return json.Marshal(receipt)
	}

	// Exercise the witness and response decoders before testing the scan.
	for _, item := range intents {
		got, err := c.Inspect(ctx, item.receipt.Ref)
		switch {
		case item.unknown:
			if !errors.Is(err, offline) {
				t.Fatalf("unknown intent fixture did not lose its reply: %v", err)
			}
		case item.cancel:
			if err != nil || got.Disposition != coord.Absent {
				t.Fatalf("unconsumed intent fixture: disposition=%q err=%v", got.Disposition, err)
			}
		default:
			if err != nil || !reflect.DeepEqual(got, item.receipt) {
				t.Fatalf("applied intent fixture did not return the exact receipt: %v", err)
			}
		}
	}
	clear(lookups)

	// A scan cancelled mid-flight stops with the context error; it neither
	// counts the interrupted intent as fenced nor resolves anything.
	cancelled, cancel := context.WithCancel(ctx)
	live := c.Invoke
	c.Invoke = func(call context.Context, _ string, _ json.RawMessage) (json.RawMessage, error) {
		cancel()
		return nil, call.Err()
	}
	if report, err := c.Recover(cancelled); !errors.Is(err, context.Canceled) || report != (RecoveryReport{}) {
		t.Errorf("cancelled Recover = %+v, %v; want no resolution and the context error", report, err)
	}
	c.Invoke = live
	if pending, err := c.Store.ListUnsettled(ctx); err != nil || len(pending) != len(intents) {
		t.Fatalf("cancelled scan changed intents: %d remain, err=%v", len(pending), err)
	}

	report, err := c.Recover(ctx)
	if report != (RecoveryReport{Settled: 1, Cancelled: 1, Fenced: 1}) {
		t.Errorf("Recover = %+v, %v; want one settled, one cancelled, and one fenced", report, err)
	}
	for id, item := range intents {
		if lookups[id]+cancellations[id] == 0 || item.cancel && cancellations[id] == 0 {
			t.Errorf("%s never resolved through the coordinator", item.run.RunID)
		}
		got, err := c.Store.InspectOperation(ctx, item.record.Request)
		if err != nil {
			t.Fatal(err)
		}
		if item.unknown {
			if !sameOperationRecord(got, item.record) {
				t.Errorf("unknown intent changed: state=%q, digest=%s", got.Result.State, got.Digest)
			}
			if grant, err := c.Store.CurrentGrant(ctx, item.run.RunID); err != nil || grant.Generation != item.receipt.Ref.Grant.Generation {
				t.Errorf("unknown intent lost its original grant fence: generation=%d, err=%v", grant.Generation, err)
			}
			continue
		}
		want, err := providerResult(item.receipt)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got.Result, want) {
			t.Errorf("%s recorded %q, want the exact %q receipt", item.run.RunID, got.Result.State, want.State)
		}
		if item.cancel {
			if _, err := c.Store.CurrentGrant(ctx, item.run.RunID); !errors.Is(err, poolstore.ErrNotFound) {
				t.Errorf("cancelled lock left a provisional grant: %v", err)
			}
		}
	}
	remaining, err := c.Store.ListUnsettled(ctx)
	if err != nil || len(remaining) != 1 || !intents[recoveryTestOperationID(t, remaining[0])].unknown {
		t.Errorf("post-recovery scan: got %d intents, err=%v; want only the unknown intent", len(remaining), err)
	}
	offered, err := c.Store.AcquireNext(ctx, poolstore.AcquireNextRequest{WorkerSession: probe, OperationKey: "after-scan", TTL: fixtureTTL})
	if !errors.Is(err, poolstore.ErrNotFound) {
		t.Errorf("unknown intent failed to fence a sibling occurrence: offer=%q err=%v", offered.Run.RowKey, err)
	}
}

func recoveryTestOperationID(t *testing.T, record poolstore.OperationRecord) string {
	t.Helper()
	cmd, err := commandFrom(record)
	if err != nil {
		t.Fatal(err)
	}
	return cmd.Ref.OperationID
}

// Recovery settles a lost terminal from the frozen command alone, so the
// rebuilt core request must equal the runner's request: an unproven drain
// that is lost here would release a capacity slot core must hold.
func TestTerminalRequestInvertsFrozenArm(t *testing.T) {
	var execution poolstore.ExecutionRef
	execution.ProjectRoot = "/root"
	execution.Binding.ExecutionID = "execution"
	unproven := executor.DrainEvidence{State: "unknown", Reason: "collector lost",
		Evidence: []execproc.ProcessEvidence{{DrainKnown: false, Owned: []execproc.ProcessIdentity{}}}}
	lock := coord.ReceiptRef{OperationID: "lock-operation"}
	resultRef := &executor.WorkspaceResultRef{Branch: "result", HeadCommit: "head"}
	cases := map[coord.PoolKind]struct {
		kind    poolstore.TerminalKind
		payload any
		ref     *executor.WorkspaceResultRef
	}{
		coord.KindComplete: {poolstore.TerminalComplete, executor.RunResult{Success: true, WorkspaceResultRef: resultRef}, resultRef},
		coord.KindFail:     {poolstore.TerminalFail, "engine exited", nil},
		coord.KindEscalate: {poolstore.TerminalEscalate, executor.EscalationEvent{Reason: "needs review"}, nil},
	}
	for kind, tc := range cases {
		t.Run(string(kind), func(t *testing.T) {
			raw, err := json.Marshal(tc.payload)
			if err != nil {
				t.Fatal(err)
			}
			drain := unproven
			want := poolstore.TerminalRequest{ExecutionRef: execution, Kind: tc.kind, OperationKey: runnerTerminalKey,
				Result: raw, ResultRef: tc.ref, Drain: &drain}
			frozen := coord.PoolCommand{Ref: coord.PoolOperationRef{Kind: kind, OperationID: "terminal"}}
			setTerminalArm(&frozen, want, tc.payload, lock)
			encoded, err := json.Marshal(frozen)
			if err != nil {
				t.Fatal(err)
			}
			var cmd coord.PoolCommand
			if err := json.Unmarshal(encoded, &cmd); err != nil {
				t.Fatal(err)
			}
			got, gotLock, err := terminalRequest(poolstore.OperationRecord{Request: poolstore.OperationRequest{Execution: &execution}}, cmd)
			if err != nil {
				t.Fatal(err)
			}
			if gotLock != lock || !sameTerminalRequest(got, want) {
				t.Errorf("rebuilt terminal request differs from the runner's:\n got %+v (lock %+v)\nwant %+v", got, gotLock, want)
			}
		})
	}
}

// Run bindings compare by identity (Binding.Equal), never by struct equality;
// every other field compares exactly.
func sameExecution(a, b *poolstore.ExecutionRef) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.WorkerSession == b.WorkerSession && a.Binding.Equal(b.Binding)
}

func sameOperationRecord(a, b poolstore.OperationRecord) bool {
	ar, br := a.Request, b.Request
	return a.Digest == b.Digest && a.Result.State == b.Result.State && bytes.Equal(a.Result.Payload, b.Result.Payload) &&
		ar.RowKey == br.RowKey && ar.Kind == br.Kind && ar.Key == br.Key && ar.AdmitUntil == br.AdmitUntil &&
		bytes.Equal(ar.Payload, br.Payload) && sameExecution(ar.Execution, br.Execution)
}

func sameTerminalRequest(a, b poolstore.TerminalRequest) bool {
	return sameExecution(&a.ExecutionRef, &b.ExecutionRef) && a.Kind == b.Kind && a.OperationKey == b.OperationKey &&
		bytes.Equal(a.Result, b.Result) && reflect.DeepEqual(a.ResultRef, b.ResultRef) &&
		a.EscalationID == b.EscalationID && reflect.DeepEqual(a.Drain, b.Drain)
}
