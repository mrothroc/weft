package fleetssh

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	joint "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
)

func TestRenewalHasReservedRelayCapacity(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started, release := make(chan struct{}), make(chan struct{})
	body := json.RawMessage(`{}`)
	peer := scriptedWorkerPeer{call: func(ctx context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
		if method == host.MethodWorkerProgress {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return body, nil
	}}
	relay := newRelay(ctx, peer, 2)
	progressDone := make(chan error, 1)
	go func() {
		_, err := relay.Call(ctx, host.MethodWorkerProgress, body)
		progressDone <- err
	}()
	select {
	case <-started:
	case err := <-progressDone:
		t.Fatalf("normal call did not reach poller: %v", err)
	case <-ctx.Done():
		t.Fatal("normal call did not reach poller")
	}

	renewalCtx, stop := context.WithTimeout(ctx, time.Second)
	defer stop()
	if _, err := relay.Call(renewalCtx, joint.MethodWorkerRenew, body); err != nil {
		t.Fatalf("renewal could not pass the blocked normal call: %v", err)
	}
	close(release)
	if err := waitWorkerResult(t, ctx, progressDone, "normal relay reply"); err != nil {
		t.Fatalf("normal call did not finish after release: %v", err)
	}
}

func TestPollerDeathLosesEveryPendingCall(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	poller, die := context.WithCancel(ctx)
	defer die()
	started := make(chan string, 2)
	peer := scriptedWorkerPeer{call: func(ctx context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
		started <- method
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	relay := newRelay(poller, peer, 2)
	replies := make(chan error, 2)
	for _, method := range []string{host.MethodWorkerProgress, joint.MethodWorkerRenew} {
		go func() {
			_, err := relay.Call(ctx, method, json.RawMessage(`{}`))
			replies <- err
		}()
	}
	for range 2 {
		select {
		case <-started:
		case err := <-replies:
			t.Fatalf("relay rejected a pending operation before poller death: %v", err)
		case <-ctx.Done():
			t.Fatal("relay never admitted both operations to the poller")
		}
	}
	die()
	for range 2 {
		if err := waitWorkerResult(t, ctx, replies, "pending call lease-loss refusal"); !errors.Is(err, executor.ErrLeaseLost) {
			t.Errorf("pending call lost its lease-loss classification: %v", err)
		}
	}
	if _, err := relay.Call(ctx, host.MethodWorkerProgress, nil); !errors.Is(err, executor.ErrLeaseLost) {
		t.Errorf("new effect was admitted after poller death: %v", err)
	}
}

type blockedProgressAuthority struct {
	*fleetAuthority
	started chan struct{}
	release chan struct{}
}

func (a *blockedProgressAuthority) Request(ctx context.Context, binding SessionBinding, req transport.Request) (json.RawMessage, error) {
	if req.Method == host.MethodWorkerProgress {
		close(a.started)
		select {
		case <-a.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return a.fleetAuthority.Request(ctx, binding, req)
}

func TestRenewalPassesBlockedOperationOnWorkerChannel(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	a := &blockedProgressAuthority{
		fleetAuthority: &fleetAuthority{},
		started:        make(chan struct{}),
		release:        make(chan struct{}),
	}
	release := sync.OnceFunc(func() { close(a.release) })
	defer release()
	renewed := make(chan struct{}, 1)
	_, _, peerDone := openWorkerSession(t, ctx, a, func(peer PeerSession) error {
		client := newWorkerClient(newRelay(ctx, peer, 2), fleetSelection, nil)
		lease, err := client.LeaseTask(ctx)
		if err != nil {
			return fmt.Errorf("lease before blocked progress: %w", err)
		}
		bound := bindingContext(ctx, lease)
		ref := lease.Run.Lease
		if err := client.AckTask(bound, ref.Token); err != nil {
			return fmt.Errorf("ack before blocked progress: %w", err)
		}
		progress := make(chan error, 1)
		go func() { progress <- client.Progress(bound, ref.Token, 45, "blocked fixture progress") }()
		select {
		case <-a.started:
		case err := <-progress:
			return fmt.Errorf("progress exited before blocking at authority: %w", err)
		case <-ctx.Done():
			return ctx.Err()
		}
		renewCtx, stop := context.WithTimeout(bound, time.Second)
		defer stop()
		if _, err := client.RenewLease(renewCtx, ref); err != nil {
			return fmt.Errorf("worker renewal could not pass blocked progress across the channel: %w", err)
		}
		renewed <- struct{}{}
		select {
		case err := <-progress:
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	select {
	case <-renewed:
		release()
		if err := waitWorkerResult(t, ctx, peerDone, "progress after renewal"); err != nil {
			t.Fatalf("progress did not finish after being unblocked: %v", err)
		}
	case err := <-peerDone:
		t.Fatalf("worker-channel reservation: %v", err)
	case <-ctx.Done():
		t.Fatal("worker renewal never passed blocked progress")
	}
}
