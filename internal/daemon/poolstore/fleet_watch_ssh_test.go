//go:build darwin || linux

package poolstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/fleetssh"
	"wefthq.dev/weft/internal/daemon/fleetssh/fleetsshtest"
)

// storeAuthority registers each authenticated channel as a real pool session.
// Production composition (958198 S3) supplies the real authority; this adapter
// is the smallest one that makes the session rows real.
type storeAuthority struct {
	s          *Store
	mu         sync.Mutex
	next       int
	registered chan fleetssh.SessionBinding
}

func (a *storeAuthority) Register(ctx context.Context, e fleetssh.Enrollment, r fleetssh.Registration) (string, error) {
	a.mu.Lock()
	a.next++
	instance := fmt.Sprintf("%s/channel-%d", e.ID, a.next)
	a.mu.Unlock()
	reg := Registration{
		WorkerSession: WorkerSession{ProjectRoot: e.Project, WorkerID: r.Worker.Identity.WorkerID, SessionInstance: instance},
		Target:        "local", Engines: r.Worker.Identity.Engines, Capacity: r.Worker.Identity.MaxParallel,
		Fleet: &FleetRegistration{EnrollmentID: e.ID, Revision: e.Revision, AuthorityEpoch: e.AuthorityEpoch, NativeScopeID: r.NativeOrigin},
	}
	if err := a.s.Register(ctx, reg); err != nil {
		return "", err
	}
	a.registered <- fleetssh.SessionBinding{EnrollmentID: e.ID, Project: e.Project, Instance: instance, Revision: e.Revision, AuthorityEpoch: e.AuthorityEpoch}
	return instance, nil
}

func (*storeAuthority) Request(context.Context, fleetssh.SessionBinding, transport.Request) (json.RawMessage, error) {
	return nil, &transport.ProtocolError{Code: "METHOD_NOT_SUPPORTED", Message: "idle fixture channel"}
}

func (*storeAuthority) Disconnect(fleetssh.SessionBinding) {}

// sshChannels is the test's coordinator: one real SSH channel per binding.
// Cancel is idempotent and non-blocking, as the LiveChannels contract requires.
type sshChannels struct {
	mu        sync.Mutex
	channels  map[fleetssh.SessionBinding]*sshChannel
	order     []fleetssh.SessionBinding
	cancelled map[fleetssh.SessionBinding]string
}

type sshChannel struct {
	cancel context.CancelCauseFunc
	done   chan error
}

func (c *sshChannels) Live() []fleetssh.SessionBinding {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.order)
}

func (c *sshChannels) Cancel(b fleetssh.SessionBinding, cause error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch, ok := c.channels[b]
	if !ok {
		return
	}
	var protocol *transport.ProtocolError
	if errors.As(cause, &protocol) {
		c.cancelled[b] = protocol.Code
	}
	ch.cancel(cause)
}

func (c *sshChannels) cancelCode(b fleetssh.SessionBinding) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cancelled[b]
}

// open dials the fixture with ServeSSH and returns once the channel registered.
func (c *sshChannels) open(t *testing.T, f fleetsshtest.SSHD, e fleetssh.Enrollment, authority *storeAuthority) fleetssh.SessionBinding {
	t.Helper()
	ctx, cancel := context.WithCancelCause(t.Context())
	done := make(chan error, 1)
	cfg := fleetssh.SSHConfig{
		Executable: f.SSH, Host: f.Host, Port: f.Port, User: f.User,
		ConfigFile: f.ConfigFile, KnownHostsFile: f.KnownHostsFile, IdentityFile: f.ClientKey,
	}
	go func() { done <- fleetssh.ServeSSH(ctx, cfg, e, authority) }()
	select {
	case b := <-authority.registered:
		c.mu.Lock()
		c.channels[b] = &sshChannel{cancel: cancel, done: done}
		c.order = append(c.order, b)
		c.mu.Unlock()
		t.Cleanup(func() { cancel(context.Canceled); <-done })
		return b
	case err := <-done:
		cancel(nil)
		t.Fatalf("fixture channel ended before registering: %v", err)
	case <-time.After(20 * time.Second):
		cancel(nil)
		t.Fatal("fixture channel did not register")
	}
	return fleetssh.SessionBinding{}
}

// ended reports whether the binding's real channel has ended within wait.
func (c *sshChannels) ended(b fleetssh.SessionBinding, wait time.Duration) bool {
	c.mu.Lock()
	ch := c.channels[b]
	c.mu.Unlock()
	select {
	case err := <-ch.done:
		ch.done <- err
		return true
	case <-time.After(wait):
		return false
	}
}

func startWatchFixture(t *testing.T, e fleetssh.Enrollment) fleetsshtest.SSHD {
	t.Helper()
	f := fleetsshtest.Start(t)
	if err := writeWatchPeerProfile(f.Dir, e); err != nil {
		t.Fatal(err)
	}
	fleetsshtest.WriteFile(t, f.Dir, "peer-active", "", 0o600)
	return f
}

func fleetSnapshot(t *testing.T, s *Store, e Enrollment) fleetssh.Enrollment {
	t.Helper()
	epoch, err := s.AuthorityEpoch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return fleetssh.Enrollment{
		ID: e.EnrollmentID, Project: e.ProjectRoot, Build: e.ExpectedBuild, Contract: e.ExpectedContract,
		Profile: e.LauncherProfile, NativeOrigin: e.NativeScopeID, Revision: e.Revision, AuthorityEpoch: epoch,
		Worker: daemonproto.WorkerRegisterParams{Identity: worker.WorkerIdentity{
			WorkerID: e.WorkerID, Engines: e.Engines, MaxParallel: e.Capacity,
		}},
	}
}

func sessionRegistration(b fleetssh.SessionBinding, e Enrollment, scope string) Registration {
	return Registration{
		WorkerSession: WorkerSession{ProjectRoot: b.Project, WorkerID: e.WorkerID, SessionInstance: b.Instance},
		Target:        "local", Engines: e.Engines, Capacity: e.Capacity,
		Fleet: &FleetRegistration{EnrollmentID: b.EnrollmentID, Revision: b.Revision, AuthorityEpoch: b.AuthorityEpoch, NativeScopeID: scope},
	}
}

// reconcileAfter runs the mutation, which returns only after its commit, and
// then reconciles: the notify-after-commit order every caller must keep.
func reconcileAfter(t *testing.T, s *Store, live *sshChannels, mutate func() error) []fleetssh.SessionBinding {
	t.Helper()
	if err := mutate(); err != nil {
		t.Fatalf("enrollment mutation: %v", err)
	}
	cancelled, err := fleetssh.ReconcileEnrollments(t.Context(), s, live)
	if err != nil {
		t.Fatalf("reconcile after commit: %v", err)
	}
	return cancelled
}

// TestFleetRevokeCancelsOnlyTheRevokedChannelOverSSH holds a real SSH channel
// open for each of two enrollments, revokes one and reconciles after the
// revocation commits. Only the revoked channel ends; the other worker's
// channel and session are untouched.
func TestFleetRevokeCancelsOnlyTheRevokedChannelOverSSH(t *testing.T) {
	root := projectRoot(t)
	s := openPool(t, root, nil)
	first, err := s.Enroll(t.Context(), enrollmentInput(t, root))
	if err != nil {
		t.Fatal(err)
	}
	secondReq := enrollmentInput(t, root)
	secondReq.EnrollmentID, secondReq.WorkerID = "enrollment-2", "worker-2"
	second, err := s.Enroll(t.Context(), secondReq)
	if err != nil {
		t.Fatal(err)
	}
	authority := &storeAuthority{s: s, registered: make(chan fleetssh.SessionBinding, 1)}
	live := &sshChannels{channels: map[fleetssh.SessionBinding]*sshChannel{}, cancelled: map[fleetssh.SessionBinding]string{}}
	firstSnap, secondSnap := fleetSnapshot(t, s, first), fleetSnapshot(t, s, second)
	revoked := live.open(t, startWatchFixture(t, firstSnap), firstSnap, authority)
	kept := live.open(t, startWatchFixture(t, secondSnap), secondSnap, authority)

	if cancelled := reconcileAfter(t, s, live, func() error { return nil }); len(cancelled) != 0 {
		t.Fatalf("reconcile with no mutation cancelled %+v", cancelled)
	}
	cancelled := reconcileAfter(t, s, live, func() error {
		_, err := s.Revoke(t.Context(), revokeRequest(first))
		return err
	})
	if !slices.Equal(cancelled, []fleetssh.SessionBinding{revoked}) {
		t.Fatalf("cancelled %+v, want only the revoked channel %+v", cancelled, revoked)
	}
	if code := live.cancelCode(revoked); code != "FLEET_ENROLLMENT_REVOKED" {
		t.Errorf("revoked channel cancel cause %q, want FLEET_ENROLLMENT_REVOKED", code)
	}
	if !live.ended(revoked, 15*time.Second) {
		t.Fatal("the revoked enrollment's real SSH channel stayed open after reconcile")
	}
	if live.ended(kept, 500*time.Millisecond) {
		t.Fatal("revocation ended another enrollment's SSH channel")
	}
	if c := committedByInstance(t, s, kept)[kept.Instance]; !c.Known || c.EnrollmentRevoked || c.Admission != fleetssh.AdmissionOpen {
		t.Errorf("other enrollment's session after revoke = %+v, want open", c)
	}
}

// TestFleetRotationKeepsTheLiveGrantChannelOverSSH holds two real channels of
// one enrollment, one with a live grant. Promotion drains the grant holder and
// fences the idle session: reconcile ends only the idle channel, so the grant
// can still renew and settle on its own channel (AC3').
func TestFleetRotationKeepsTheLiveGrantChannelOverSSH(t *testing.T) {
	root := projectRoot(t)
	s := openPool(t, root, nil)
	e, err := s.Enroll(t.Context(), enrollmentInput(t, root))
	if err != nil {
		t.Fatal(err)
	}
	snap := fleetSnapshot(t, s, e)
	f := startWatchFixture(t, snap)
	authority := &storeAuthority{s: s, registered: make(chan fleetssh.SessionBinding, 1)}
	live := &sshChannels{channels: map[fleetssh.SessionBinding]*sshChannel{}, cancelled: map[fleetssh.SessionBinding]string{}}
	holder := live.open(t, f, snap, authority)
	idle := live.open(t, f, snap, authority)
	enqueueFleetTestRun(t, s, "running", e.Engines[0])
	mustOffer(t, s, sessionRegistration(holder, e, e.NativeScopeID), "holder-poll")

	next := successorEnrollment(e, e.NativeScopeID)
	cancelled := reconcileAfter(t, s, live, func() error {
		pending := mustStageEnrollment(t, s, e, next)
		_, err := s.CompleteEnrollmentProof(t.Context(), pending, fleetssh.ReadinessResult{ScopeID: next.NativeScopeID, Build: next.ExpectedBuild}, nil)
		return err
	})
	if !slices.Equal(cancelled, []fleetssh.SessionBinding{idle}) {
		t.Fatalf("cancelled %+v, want only the idle channel %+v", cancelled, idle)
	}
	if code := live.cancelCode(idle); code != "FLEET_ENROLLMENT_CHANGED" {
		t.Errorf("idle channel cancel cause %q, want FLEET_ENROLLMENT_CHANGED", code)
	}
	if !live.ended(idle, 15*time.Second) {
		t.Fatal("the fenced idle channel stayed open after reconcile")
	}
	if live.ended(holder, 500*time.Millisecond) {
		t.Fatal("rotation ended the channel of a session that still holds a live grant")
	}
}
