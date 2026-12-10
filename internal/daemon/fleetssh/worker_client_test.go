package fleetssh

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	joint "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/worker"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
)

var (
	_ worker.TaskLeaser    = (*workerClient)(nil)
	_ worker.LeaseRenewer  = (*workerClient)(nil)
	_ worker.LeaseDecliner = (*workerClient)(nil)
	_ executor.TaskSource  = (*workerClient)(nil)
)

var fixtureWorkerMethods = []string{
	joint.MethodWorkerLease, joint.MethodWorkerRenew, joint.MethodWorkerDecline,
	joint.MethodWorkerLease, host.MethodWorkerAck, host.MethodWorkerProgress, joint.MethodWorkerComplete,
	joint.MethodWorkerLease, joint.MethodWorkerFail,
	joint.MethodWorkerLease, joint.MethodWorkerEscalate,
}

func runFixtureWorkerOperations(ctx context.Context, peer PeerSession) error {
	relay := newRelay(ctx, peer, 2)
	client := newWorkerClient(relay, fleetSelection, nil)
	for _, outcome := range []string{"decline", "complete", "fail", "escalate"} {
		lease, err := client.LeaseTask(ctx)
		if err != nil {
			return fmt.Errorf("lease for %s: %w", outcome, err)
		}
		if lease == nil || lease.TaskID != "fixture-task" || lease.ExecutionID == "" || lease.Run.RunID != "run-fixture" ||
			lease.Run.Lease.Token == "" || lease.Run.Lease.Generation == "" || lease.TaskToken != "" {
			return errors.New("lease did not preserve the exact task-backed grant")
		}
		bound, ref := bindingContext(ctx, lease), lease.Run.Lease
		switch outcome {
		case "decline":
			renewed, err := client.RenewLease(bound, ref)
			if err != nil {
				return fmt.Errorf("renew before entry: %w", err)
			}
			if renewed.Lease != ref || renewed.FleetRemaining != fixtureTTL || !renewed.ServerTime.IsZero() || !renewed.ExpiresAt.IsZero() {
				return errors.New("renewal did not preserve the grant and duration-only acknowledgment")
			}
			err = client.DeclineLease(bound, ref)
			if err != nil {
				return fmt.Errorf("decline before entry: %w", err)
			}
		case "complete":
			if err := client.AckTask(bound, ref.Token); err != nil {
				return fmt.Errorf("acknowledge ownership: %w", err)
			}
			if err := client.Progress(bound, ref.Token, 45, "fixture progress"); err != nil {
				return fmt.Errorf("report progress: %w", err)
			}
			if err := client.Complete(bound, ref.Token, executor.RunResult{}); err != nil {
				return fmt.Errorf("complete: %w", err)
			}
		case "fail":
			if err := client.Fail(bound, ref.Token, "fixture failure"); err != nil {
				return fmt.Errorf("fail: %w", err)
			}
		case "escalate":
			if err := client.Escalate(bound, ref.Token, executor.EscalationEvent{}); err != nil {
				return fmt.Errorf("escalate: %w", err)
			}
		}
	}
	return nil
}

func openWorkerSession(t *testing.T, ctx context.Context, a Authority, ready func(PeerSession) error) (net.Conn, <-chan error, <-chan error) {
	t.Helper()
	server, remote := fixturePipe(t, ctx)
	serverDone, peerDone := make(chan error, 1), make(chan error, 1)
	e := fixtureEnrollment()
	go func() {
		defer func() { _ = server.Close() }()
		serverDone <- ServeSession(ctx, server, server, e, a)
	}()
	go func() {
		defer func() { _ = remote.Close() }()
		peerDone <- RunPeer(ctx, remote, remote, e.Contract, fixtureRegistration(e), PeerOptions{Prune: func(context.Context) error { return nil }}, ready)
	}()
	return server, serverDone, peerDone
}

func waitWorkerResult[T any](t *testing.T, ctx context.Context, ch <-chan T, what string) T {
	t.Helper()
	select {
	case result := <-ch:
		return result
	case <-ctx.Done():
		t.Fatalf("timed out waiting for %s: %v", what, ctx.Err())
		var zero T
		return zero
	}
}

func checkWorkerOperations(t *testing.T, a *fleetAuthority) {
	t.Helper()
	calls, grant, drains := a.snapshot()
	e := fixtureEnrollment()
	bound := SessionBinding{EnrollmentID: e.ID, Project: e.Project, Instance: "authority-session-1",
		Revision: e.Revision, AuthorityEpoch: e.AuthorityEpoch}
	var methods []string
	for _, call := range calls {
		methods = append(methods, call.method)
		if call.session != bound {
			t.Errorf("%s took authority identity from outside the registered channel: %+v", call.method, call.session)
		}
	}
	if !reflect.DeepEqual(methods, fixtureWorkerMethods) {
		t.Errorf("authority methods = %v, want %v exactly once and in order", methods, fixtureWorkerMethods)
	}
	if grant.lease.LeaseToken != "" || drains != 0 {
		t.Fatal("terminal effects did not settle their grants exactly once")
	}
}

func TestWorkerOperationsOverPipe(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	a := &fleetAuthority{}
	_, serverDone, peerDone := openWorkerSession(t, ctx, a, func(peer PeerSession) error {
		return runFixtureWorkerOperations(ctx, peer)
	})
	if err := waitWorkerResult(t, ctx, peerDone, "worker operation matrix"); err != nil {
		t.Fatalf("worker operation matrix: %v", err)
	}
	if err := waitWorkerResult(t, ctx, serverDone, "coordinator EOF"); !isQuietSessionEnd(err) {
		t.Fatalf("coordinator after worker operation matrix: %v", err)
	}
	checkWorkerOperations(t, a)
}

func TestWorkerLeaseNoWorkAndTasklessGrant(t *testing.T) {
	for _, noWork := range []bool{true, false} {
		name := "taskless"
		if noWork {
			name = "no_work"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			a := &fleetAuthority{empty: noWork, taskless: true}
			_, _, peerDone := openWorkerSession(t, ctx, a, func(peer PeerSession) error {
				client := newWorkerClient(newRelay(ctx, peer, 2), fleetSelection, nil)
				lease, err := client.LeaseTask(ctx)
				if noWork {
					if lease == nil && errors.Is(err, executor.ErrNoTasks) {
						return nil
					}
					return fmt.Errorf("explicit no-work reply did not return ErrNoTasks: %v", err)
				}
				if err != nil {
					return fmt.Errorf("explicit taskless grant refused: %w", err)
				}
				if lease == nil || lease.TaskID != "" || lease.Run.RunID == "" || lease.Run.Lease.Token == "" {
					return errors.New("taskless grant did not preserve an exact binding")
				}
				return client.DeclineLease(bindingContext(ctx, lease), lease.Run.Lease)
			})
			if err := waitWorkerResult(t, ctx, peerDone, "lease discriminator"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

type scriptedWorkerPeer struct {
	call func(context.Context, string, json.RawMessage) (json.RawMessage, error)
}

func (p scriptedWorkerPeer) Instance() string { return "authority-session-1" }

func (p scriptedWorkerPeer) Call(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
	return p.call(ctx, method, raw)
}

func TestWorkerReplyStrictDecoding(t *testing.T) {
	for _, method := range fixtureWorkerMethods {
		// Exercise every reply decoder once.
		if method == joint.MethodWorkerLease {
			continue
		}
		t.Run(method, func(t *testing.T) {
			for _, variant := range []string{"unknown_field", "duplicate_field", "case_alias", "missing_binding"} {
				t.Run(variant, func(t *testing.T) {
					a := &fleetAuthority{}
					binding := SessionBinding{Instance: "authority-session-1"}
					peer := scriptedWorkerPeer{call: func(ctx context.Context, got string, raw json.RawMessage) (json.RawMessage, error) {
						if got == joint.MethodWorkerLease {
							req := fleetRequest(got, raw)
							return a.Request(ctx, binding, req)
						}
						if got != method {
							t.Errorf("worker sent %s, want %s", got, method)
						}
						echo := joint.BindingFromContext(ctx)
						if variant == "missing_binding" {
							echo = joint.WorkerExecutionBinding{}
						}
						ack := joint.FleetWorkerAck{Version: 1, WorkerExecutionBinding: echo}
						reply := fleetMarshal(t, ack)
						if got == joint.MethodWorkerRenew {
							reply = fleetMarshal(t, joint.FleetRenewalAck{FleetWorkerAck: ack, Remaining: fixtureTTL})
						}
						return corruptWorkerAck(reply, variant), nil
					}}
					client := newWorkerClient(peer, fleetSelection, nil)
					lease, err := client.LeaseTask(t.Context())
					if err != nil {
						t.Fatalf("valid lease setup before malformed %s reply: %v", method, err)
					}
					err = callFixtureWorkerEffect(bindingContext(t.Context(), lease), client, method, lease.Run.Lease)
					assertNoEcho(t, "", err)
					requireCode(t, err, transport.ProtocolCodeInvalid)
				})
			}
		})
	}
}

func corruptWorkerAck(reply json.RawMessage, variant string) json.RawMessage {
	switch variant {
	case "unknown_field":
		return addJSON(reply, `,"rejected_fixture_field":"`+redactionCanary+`"`)
	case "duplicate_field":
		return addJSON(reply, `,"execution_id":"`+redactionCanary+`"`)
	case "case_alias":
		return json.RawMessage(strings.Replace(string(reply), `"execution_id"`, `"Execution_ID"`, 1))
	default:
		return reply
	}
}

func callFixtureWorkerEffect(ctx context.Context, client *workerClient, method string, ref executor.LeaseRef) error {
	switch method {
	case host.MethodWorkerAck:
		return client.AckTask(ctx, ref.Token)
	case joint.MethodWorkerRenew:
		_, err := client.RenewLease(ctx, ref)
		return err
	case joint.MethodWorkerDecline:
		return client.DeclineLease(ctx, ref)
	case host.MethodWorkerProgress:
		return client.Progress(ctx, ref.Token, 45, "fixture progress")
	case joint.MethodWorkerComplete:
		return client.Complete(ctx, ref.Token, executor.RunResult{})
	case joint.MethodWorkerFail:
		return client.Fail(ctx, ref.Token, "fixture failure")
	case joint.MethodWorkerEscalate:
		return client.Escalate(ctx, ref.Token, executor.EscalationEvent{})
	}
	return fmt.Errorf("unknown fixture effect %s", method)
}

func TestWorkerReplyIDMismatch(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	local, remote := fixturePipe(t, ctx)
	e := fixtureEnrollment()
	done := make(chan error, 1)
	params := fleetMarshal(t, fleetSelection)
	go func() {
		defer func() { _ = remote.Close() }()
		done <- RunPeer(ctx, remote, remote, e.Contract, fixtureRegistration(e), PeerOptions{Prune: func(context.Context) error { return nil }}, func(p PeerSession) error {
			_, err := p.Call(ctx, joint.MethodWorkerLease, params)
			return err
		})
	}()
	wire := newFrames(local, local)
	var init transport.InitMessage
	if raw, err := wire.read(ctx); err != nil || !decodeFrame(raw, &init) || init.Type != transport.TypeInit {
		t.Fatalf("fixture did not receive peer init: %v", err)
	}
	if err := wire.write(ctx, transport.InitResponse{
		Type: transport.TypeInitResponse, Name: "fixture", Version: "1",
		Components: []string{daemonComponent}, ProtocolVersion: e.Contract,
	}); err != nil {
		t.Fatal(err)
	}
	reg, err := wire.readRequest(ctx)
	if err != nil || reg.Method != host.MethodWorkerRegister {
		t.Fatalf("fixture did not receive registration: %v", err)
	}
	registered := fleetMarshal(t, RegisterResult{SessionInstance: "authority-session-1"})
	if err := wire.reply(ctx, reg.RequestID, registered); err != nil {
		t.Fatal(err)
	}
	req, readErr := wire.readRequest(ctx)
	if readErr != nil {
		err := waitWorkerResult(t, ctx, done, "worker lease call")
		if errors.Is(readErr, io.EOF) {
			t.Fatalf("worker lease was rejected before reply correlation could run: %v", err)
		}
		t.Fatalf("read worker request: %v", readErr)
	}
	if req.Method != joint.MethodWorkerLease {
		t.Fatal("fixture did not observe a worker lease call")
	}
	if err := wire.reply(ctx, redactionCanary, json.RawMessage(`{"version":1,"no_work":true}`)); err != nil {
		t.Fatal(err)
	}
	err = waitWorkerResult(t, ctx, done, "mismatched worker reply refusal")
	assertNoEcho(t, "", err)
	requireCode(t, err, transport.ProtocolCodeInvalidMessage)
}

func TestWorkerLeaseReplyStrictDecoding(t *testing.T) {
	for _, variant := range []string{"unknown_field", "duplicate_field", "case_alias", "provider_credential"} {
		t.Run(variant, func(t *testing.T) {
			a := &fleetAuthority{}
			peer := scriptedWorkerPeer{call: func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				result, err := a.Request(ctx, SessionBinding{Instance: "authority-session-1"}, fleetRequest(method, raw))
				if err != nil {
					return nil, err
				}
				switch variant {
				case "unknown_field":
					return addJSON(result, `,"rejected_fixture_field":"`+redactionCanary+`"`), nil
				case "duplicate_field":
					return addJSON(result, `,"remaining_ns":"`+redactionCanary+`"`), nil
				case "case_alias":
					return json.RawMessage(strings.Replace(string(result), `"remaining_ns"`, `"Remaining_NS"`, 1)), nil
				default:
					return json.RawMessage(strings.Replace(string(result), `"grant":{`, `"grant":{"task_token":"`+redactionCanary+`",`, 1)), nil
				}
			}}
			lease, err := newWorkerClient(peer, fleetSelection, nil).LeaseTask(t.Context())
			if lease != nil {
				t.Error("malformed fleet reply exposed a lease")
			}
			assertNoEcho(t, "", err)
			requireCode(t, err, transport.ProtocolCodeInvalid)
		})
	}
}

func TestWorkerGrantDurationIncludesRelayDelay(t *testing.T) {
	a := &fleetAuthority{}
	var elapsed atomic.Int64
	const relayDelay = 1200 * time.Millisecond
	peer := scriptedWorkerPeer{call: func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method == joint.MethodWorkerLease {
			elapsed.Add(int64(relayDelay))
		}
		return a.Request(ctx, SessionBinding{Instance: "authority-session-1"}, fleetRequest(method, raw))
	}}
	now := func() time.Time { return time.Unix(0, elapsed.Load()) }
	client := newWorkerClient(newRelay(t.Context(), peer, 2), fleetSelection, now)
	lease, err := client.LeaseTask(t.Context())
	if err != nil {
		t.Fatalf("live grant refused after relay delay: %v", err)
	}
	bound := bindingContext(t.Context(), lease)
	ref := lease.Run.Lease
	const deadline = fixtureTTL - fixtureTTL/100
	elapsed.Store(int64(deadline - time.Nanosecond))
	if err := client.AckTask(bound, ref.Token); err != nil {
		t.Fatalf("grant was closed before its conservative request-start deadline: %v", err)
	}
	elapsed.Store(int64(deadline))
	if err := client.Progress(bound, ref.Token, 80, "past deadline"); !errors.Is(err, executor.ErrLeaseLost) {
		t.Fatalf("grant outlived its request-start deadline: %v", err)
	}
	calls, _, _ := a.snapshot()
	if len(calls) != 2 || calls[1].method != host.MethodWorkerAck {
		t.Fatal("expired worker progress reached the coordinator")
	}
}
