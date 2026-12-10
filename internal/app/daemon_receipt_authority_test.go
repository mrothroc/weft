package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

func receiptBackend(p *journalProtocolProvider) daemonproto.DispatchLifecycleBackend {
	return mcp.NewProtocolLifecycleBackend(func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		return p.HandleComponentRequest(ctx, "daemon", method, raw)
	})
}
func receiptReserveParams(root, namespace, id string) daemonproto.WorkSessionReserveParams {
	return daemonproto.WorkSessionReserveParams{Version: 1, PreparationID: id, ExpectedProviderNamespace: namespace, Begin: daemonproto.DispatchSessionBegin{TaskID: "task", RepoRoot: root, AgentID: "daemon", ExecutionSource: "enqueue", Metadata: map[string]string{}}}
}
func receiptErrorKind(err error) string {
	var p *plugin.ProtocolError
	if errors.As(err, &p) {
		return p.ErrorKind()
	}
	return ""
}

func TestReceiptOwnershipRealProviderConcurrentPreparations(t *testing.T) {
	root := characterizationAppIsolation(t)
	p, store := journalAppProvider(t, root)
	backend := receiptBackend(p)
	contract, err := backend.Contract(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	const contenders = 8
	type outcome struct {
		grant  daemonproto.WorkSessionReserveResult
		err    error
		params daemonproto.WorkSessionReserveParams
	}
	outcomes := make(chan outcome, contenders)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range contenders {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			params := receiptReserveParams(root, contract.ProviderNamespace, fmt.Sprintf("preparation-%d", i))
			grant, e := backend.Reserve(t.Context(), params)
			outcomes <- outcome{grant, e, params}
		}()
	}
	close(start)
	wg.Wait()
	close(outcomes)
	var owner outcome
	winners := 0
	for out := range outcomes {
		if out.err == nil {
			winners++
			owner = out
		} else if receiptErrorKind(out.err) != daemonproto.ErrorKindSessionReserved {
			t.Fatalf("unexpected contender classifier: %s", receiptErrorKind(out.err))
		}
	}
	if winners != 1 {
		t.Fatalf("exclusive reservation grants=%d, want 1", winners)
	}
	receiptCount(t, store.DB(), "SELECT count(*) FROM dispatch_session_reservations", 1)
	receiptCount(t, store.DB(), "SELECT count(*) FROM work_sessions WHERE status='active'", 1)
	release := daemonproto.WorkSessionReleaseParams{Version: 1, PreparationID: owner.grant.PreparationID, SessionID: owner.grant.SessionID, OwnershipToken: "wrong-owner-token", ExpectedProviderNamespace: contract.ProviderNamespace}
	if _, err = backend.Release(t.Context(), release); receiptErrorKind(err) != daemonproto.ErrorKindSessionOwnership {
		t.Fatalf("wrong owner classifier=%s", receiptErrorKind(err))
	}
	replay, err := backend.Reserve(t.Context(), owner.params)
	if err != nil || replay != owner.grant {
		t.Fatal("wrong-token release changed original reservation")
	}
	receiptCount(t, store.DB(), "SELECT count(*) FROM work_sessions WHERE status='active'", 1)
	release.OwnershipToken = owner.grant.OwnershipToken
	first, err := backend.Release(t.Context(), release)
	if err != nil {
		t.Fatal(err)
	}
	second, err := backend.Release(t.Context(), release)
	if err != nil || second != first {
		t.Fatal("release replay changed tombstone")
	}
	replay, err = backend.Reserve(t.Context(), owner.params)
	if err != nil || replay.State != "released" || replay.SessionID != owner.grant.SessionID {
		t.Fatal("late reserve revived released preparation")
	}
	next, err := backend.Reserve(t.Context(), receiptReserveParams(root, contract.ProviderNamespace, "successor"))
	if err != nil || next.SessionID == owner.grant.SessionID || next.OwnershipToken == owner.grant.OwnershipToken {
		t.Fatal("successor shared predecessor authority")
	}
	if _, err = backend.Release(t.Context(), release); err != nil {
		t.Fatal(err)
	}
	receiptCount(t, store.DB(), "SELECT count(*) FROM work_sessions WHERE status='active' AND id=?", 1, next.SessionID)
	receiptCount(t, store.DB(), "SELECT count(*) FROM work_sessions", 2)
}

func TestReceiptFencingRealProviderDelayedApply(t *testing.T) {
	for _, kind := range []string{"reopen", "restore", "abandon", "seal_rejected"} {
		t.Run(kind, func(t *testing.T) {
			root := characterizationAppIsolation(t)
			p, store := journalAppProvider(t, root)
			receiptExec(t, store.DB(), "UPDATE tasks SET status='escalated' WHERE id='task'")
			b := receiptBackend(p)
			c, err := b.Contract(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			grant, err := b.Reserve(t.Context(), receiptReserveParams(root, c.ProviderNamespace, "fence-preparation"))
			if err != nil {
				t.Fatal(err)
			}
			binding := daemonproto.DispatchLifecycleBinding{AuthorityID: "authority", Scope: root, AdmissionKey: "occurrence", ProviderAdmissionKey: "provider-key", RunID: "fence-run", InputDigest: strings.Repeat("a", 64), TaskID: "task", EscalationID: "escalation", SessionID: grant.SessionID, PreparationID: grant.PreparationID, RepoRoot: root}
			open := daemonproto.DispatchLifecycleOpenParams{Version: 1, Binding: binding, Generation: "1", ClaimID: "old", OwnershipToken: grant.OwnershipToken, ExpectedProviderNamespace: c.ProviderNamespace}
			old, err := b.Open(t.Context(), open)
			if err != nil {
				t.Fatal(err)
			}
			actor, reason := hostproto.RedispatchClaimant, "frozen retry reason"
			command := daemonproto.DispatchLifecycleCommand{Kind: kind}
			if kind == "reopen" || kind == "restore" {
				command.Actor = &actor
				command.Reason = &reason
			}
			digest, err := daemonproto.DispatchLifecycleCommandDigest(binding, command)
			if err != nil {
				t.Fatal(err)
			}
			delayed := daemonproto.DispatchLifecycleApplyParams{Version: 1, Binding: binding, Handle: old.Handle, EffectID: "effect-" + kind, CommandDigest: digest, Command: command, ExpectedProviderNamespace: c.ProviderNamespace}
			// The request is frozen under epoch one, held before Send, and delivered only
			// after epoch two has durably committed its receipt through the same stdio path.
			ready, deliver := make(chan struct{}), make(chan struct{})
			t.Cleanup(func() {
				select {
				case <-deliver:
				default:
					close(deliver)
				}
			})
			result := make(chan error, 1)
			go func() { close(ready); <-deliver; _, e := b.Apply(t.Context(), delayed); result <- e }()
			<-ready
			open.Generation = "2"
			open.ClaimID = "new"
			current, err := b.Open(t.Context(), open)
			if err != nil {
				t.Fatal(err)
			}
			seal := daemonproto.DispatchLifecycleCommand{Kind: "seal_rejected"}
			digest, err = daemonproto.DispatchLifecycleCommandDigest(binding, seal)
			if err != nil {
				t.Fatal(err)
			}
			applied, err := b.Apply(t.Context(), daemonproto.DispatchLifecycleApplyParams{Version: 1, Binding: binding, Handle: current.Handle, EffectID: "current-seal", CommandDigest: digest, Command: seal, ExpectedProviderNamespace: c.ProviderNamespace})
			if err != nil {
				t.Fatal(err)
			}
			before, err := json.Marshal(applied.Receipt)
			if err != nil {
				t.Fatal(err)
			}
			close(deliver)
			if err = <-result; receiptErrorKind(err) != daemonproto.ErrorKindLifecycleFenced {
				t.Fatalf("old %s lost typed fence: %s", kind, receiptErrorKind(err))
			}
			snapshot, err := b.Read(t.Context(), daemonproto.DispatchLifecycleReadParams{Version: 1, Binding: binding, Handle: current.Handle, ExpectedProviderNamespace: c.ProviderNamespace})
			if err != nil {
				t.Fatal(err)
			}
			after, err := json.Marshal(snapshot.Receipts)
			if err != nil {
				t.Fatal(err)
			}
			if len(snapshot.Receipts) != 1 || string(after) != "["+string(before)+"]" {
				t.Fatal("stale RPC changed retained receipt")
			}
			receiptCount(t, store.DB(), "SELECT count(*) FROM tasks WHERE id='task' AND status='escalated'", 1)
			receiptCount(t, store.DB(), "SELECT count(*) FROM work_sessions WHERE id=? AND status='active'", 1, grant.SessionID)
			if _, err = b.Open(t.Context(), daemonproto.DispatchLifecycleOpenParams{Version: 1, Binding: binding, Generation: "1", ClaimID: "old", OwnershipToken: grant.OwnershipToken, ExpectedProviderNamespace: c.ProviderNamespace}); receiptErrorKind(err) != daemonproto.ErrorKindLifecycleFenced {
				t.Fatal("delayed old open replaced newer handle")
			}
		})
	}
}

func TestReceiptFencingRealProviderDelayedEnqueue(t *testing.T) {
	root := characterizationAppIsolation(t)
	p, store := journalAppProvider(t, root)
	tr := &journalAppTransport{provider: p, store: store, fault: "before_send"}
	tool, _ := journalAppBindings(t, root, tr)
	_, _ = journalAppCrashCall(t, tool, false, root)
	if len(tr.guardedParams) != 1 {
		t.Fatal("frozen queue intent not reached")
	}
	old := tr.guardedParams[0]
	backend := receiptBackend(p)
	current, err := backend.Open(t.Context(), daemonproto.DispatchLifecycleOpenParams{Version: 1, Binding: *old.LifecycleBinding, Generation: "2", ClaimID: "new-queue-owner", OwnershipToken: old.SessionOwnershipToken, ExpectedProviderNamespace: old.ExpectedDedupNamespaceID})
	if err != nil {
		t.Fatal(err)
	}
	next := old
	next.LifecycleHandle = &current.Handle
	encoded, err := json.Marshal(next)
	if err != nil {
		t.Fatal(err)
	}
	first, err := p.HandleComponentRequest(t.Context(), "daemon", hostproto.MethodEnqueue, encoded)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = hostproto.DecodeGuardedEnqueueResult(first, next); err != nil {
		t.Fatal(err)
	}
	delayed, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.HandleComponentRequest(t.Context(), "daemon", hostproto.MethodEnqueue, delayed)
	if receiptErrorKind(err) != daemonproto.ErrorKindLifecycleFenced {
		t.Fatalf("delayed enqueue lost typed fence: %s", receiptErrorKind(err))
	}
	after, err := p.HandleComponentRequest(t.Context(), "daemon", hostproto.MethodEnqueue, encoded)
	if err != nil || string(after) != string(first) {
		t.Fatal("stale enqueue replaced current receipt")
	}
	receiptCount(t, store.DB(), "SELECT count(*) FROM task_queue", 1)
	receiptCount(t, store.DB(), "SELECT count(*) FROM dispatch_lifecycle_receipts WHERE effect_kind='acceptance'", 1)
	receiptCount(t, store.DB(), "SELECT count(*) FROM dispatch_session_reservations WHERE state='transferred'", 1)
}
