package fleetssh

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
)

type fakeReconnectClock struct {
	now    time.Time
	sleeps []time.Duration
}

func (c *fakeReconnectClock) Now() time.Time { return c.now }

func (c *fakeReconnectClock) Sleep(ctx context.Context, delay time.Duration) error {
	c.sleeps = append(c.sleeps, delay)
	c.now = c.now.Add(delay)
	return ctx.Err()
}

func TestReconnectBackoffCapAndStableReset(t *testing.T) {
	clock := &fakeReconnectClock{now: time.Unix(100, 0)}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	e := fixtureEnrollment()
	samples := []float64{0, .5, .5, .5, .5, .5, .75, .5, .5}
	want := []time.Duration{
		500 * time.Millisecond, 1500 * time.Millisecond, 3 * time.Second, 6 * time.Second,
		12 * time.Second, 22500 * time.Millisecond, 26250 * time.Millisecond,
		750 * time.Millisecond, 1500 * time.Millisecond,
	}
	var attempts, draws int
	err := Reconnect(ctx, e, ReconnectPolicy{
		Clock: clock, StableReady: 10 * time.Second,
		RandFloat64: func() float64 {
			if draws >= len(samples) {
				t.Fatal("unexpected extra jitter draw")
			}
			draws++
			return samples[draws-1]
		},
	}, func(_ context.Context, got Enrollment, ready func()) error {
		attempts++
		if !reflect.DeepEqual(e, got) {
			t.Fatal("reconnect changed enrollment")
		}
		switch attempts {
		case 2:
			ready()
			clock.now = clock.now.Add(time.Second) // Brief readiness keeps the backoff.
		case 8:
			ready()
			clock.now = clock.now.Add(11 * time.Second)
		case len(want) + 1:
			cancel()
			return context.Canceled
		}
		return io.ErrUnexpectedEOF
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("reconnect did not run to cancellation: %v", err)
	}
	if attempts != len(want)+1 || draws != len(want) || !reflect.DeepEqual(clock.sleeps, want) {
		t.Fatalf("backoff = %v, attempts = %d, draws = %d, want %v and %d attempts", clock.sleeps, attempts, draws, want, len(want)+1)
	}
}

func TestReconnectParksDefinitiveRefusals(t *testing.T) {
	for _, code := range []string{
		"FLEET_HOST_PIN_MISSING", "FLEET_HOST_PIN_MISMATCH", "FLEET_CLIENT_KEY_REJECTED",
		"FLEET_ENROLLMENT_REVOKED", "FLEET_BUILD_MISMATCH", "FLEET_CONTRACT_MISMATCH",
		"FLEET_ENROLLMENT_MISMATCH", "FLEET_WRONG_MODE",
	} {
		t.Run(code, func(t *testing.T) {
			clock := &fakeReconnectClock{now: time.Unix(100, 0)}
			calls := 0
			err := Reconnect(t.Context(), fixtureEnrollment(), ReconnectPolicy{
				Clock:       clock,
				RandFloat64: func() float64 { t.Fatal("definitive refusal attempted backoff"); return 0 },
			}, func(context.Context, Enrollment, func()) error {
				calls++
				if calls > 1 {
					t.Fatal("definitive refusal retried")
				}
				return fmt.Errorf("session refused: %w", &transport.ProtocolError{Code: code, Message: "fixture refusal"})
			})
			requireCode(t, err, code)
			if calls != 1 || len(clock.sleeps) != 0 {
				t.Fatal("definitive refusal did not park after one attempt")
			}
		})
	}
}

func TestReconnectIssuesNewSessionWithoutGrantInheritance(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	e := fixtureEnrollment()
	a := &fixtureAuthority{}
	clock := &fakeReconnectClock{now: time.Unix(100, 0)}
	var instances []string
	var replies []fixtureReply
	err := Reconnect(ctx, e, ReconnectPolicy{
		Clock: clock, RandFloat64: func() float64 { return .5 },
	}, func(ctx context.Context, enrollment Enrollment, ready func()) error {
		if !reflect.DeepEqual(e, enrollment) {
			t.Fatal("reconnect changed enrollment")
		}
		local, remote := fixturePipe(t, ctx)
		done := make(chan error, 1)
		go func() {
			defer func() { _ = local.Close() }()
			done <- ServeSession(ctx, local, local, enrollment, a)
		}()
		err := RunPeer(ctx, remote, remote, enrollment.Contract, fixtureRegistration(enrollment), PeerOptions{Prune: func(context.Context) error { return nil }}, func(p PeerSession) error {
			ready()
			reply, err := fixtureCall(ctx, p)
			if err == nil {
				instances = append(instances, p.Instance())
				replies = append(replies, reply)
			}
			return err
		})
		_ = remote.Close()
		serverErr := <-done
		if err != nil || (serverErr != nil && !errors.Is(serverErr, io.EOF)) {
			t.Fatalf("session exchange failed: peer=%v coordinator=%v", err, serverErr)
		}
		if len(instances) == 2 {
			cancel()
			return context.Canceled
		}
		return io.ErrUnexpectedEOF
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("replacement session did not reach ready: %v", err)
	}
	if !reflect.DeepEqual(instances, []string{"authority-session-1", "authority-session-2"}) {
		t.Fatalf("peer session instances = %v, want two distinct authority-issued instances", instances)
	}
	if !reflect.DeepEqual(replies, []fixtureReply{{Ready: true, HasGrant: true}, {Ready: true}}) {
		t.Fatalf("fixture authority grant visibility = %+v, want old grant inaccessible to replacement", replies)
	}
	if a.grantOwner != instances[0] || !reflect.DeepEqual(a.disconnected, a.bindings) || len(a.bindings) != 2 || a.bindings[0].Instance != instances[0] || a.bindings[1].Instance != instances[1] {
		t.Fatal("authority did not observe two channel-bound requests and disconnects")
	}
}
