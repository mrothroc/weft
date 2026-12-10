package dispatch_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/testutil/receiptprovider"
)

func occurrenceLock(ctx context.Context, s *admissionstore.Store, r admissionstore.Record, fn func() error) error {
	return s.WithOccurrenceEffectLock(ctx, r, fn)
}

func occurrenceRecord(t *testing.T, path, key string) admissionstore.Record {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	var run string
	err = db.QueryRowContext(t.Context(), "SELECT run_id FROM dispatch_admissions WHERE operation_key=?", key).Scan(&run)
	err = errors.Join(err, db.Close())
	if err != nil {
		t.Fatal(err)
	}
	v, err := admissionstore.New(path).InspectRecovery(t.Context(), admissionstore.RecoverySelector{Key: key, RunID: run}, "owner-test")
	if err != nil {
		t.Fatal(err)
	}
	return v.Record
}

type parkedOwnerQueue struct {
	*redispatchProbe
	phase            string
	entered, release chan struct{}
	parked           atomic.Bool
}

func (q *parkedOwnerQueue) park(ctx context.Context, phase string) {
	if phase == q.phase && q.parked.CompareAndSwap(false, true) {
		close(q.entered)
		select {
		case <-q.release:
		case <-ctx.Done():
		}
	}
}
func (q *parkedOwnerQueue) LifecycleBackend(ctx context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	b, err := q.redispatchProbe.LifecycleBackend(ctx)
	return parkedOwnerBackend{DispatchLifecycleBackend: b, q: q}, err
}
func (q *parkedOwnerQueue) SubmitGuarded(ctx context.Context, p hostproto.EnqueueParams) (hostproto.EnqueueResult, error) {
	q.park(ctx, "submit")
	return q.redispatchProbe.SubmitGuarded(ctx, p)
}

type parkedOwnerBackend struct {
	daemonproto.DispatchLifecycleBackend
	q *parkedOwnerQueue
}

func (b parkedOwnerBackend) Open(ctx context.Context, p daemonproto.DispatchLifecycleOpenParams) (daemonproto.DispatchLifecycleOpenResult, error) {
	b.q.park(ctx, "open")
	return b.DispatchLifecycleBackend.Open(ctx, p)
}
func (b parkedOwnerBackend) Apply(ctx context.Context, p daemonproto.DispatchLifecycleApplyParams) (daemonproto.DispatchLifecycleApplyResult, error) {
	b.q.park(ctx, "apply")
	return b.DispatchLifecycleBackend.Apply(ctx, p)
}

// The Service is the owner; an independent Store is the contender. Parking
// outside the provider's mutex ensures only host ownership can exclude it.
func TestServiceProviderEpochSameOccurrenceExclusion(t *testing.T) {
	for _, phase := range []string{"open", "apply", "submit"} {
		t.Run(phase, func(t *testing.T) {
			d, p := newRedispatchFixture(t)
			q := &parkedOwnerQueue{redispatchProbe: p, phase: phase, entered: make(chan struct{}), release: make(chan struct{})}
			d.Enqueuer = q
			prepared := prepareRedispatch(t, d, "owner-key")
			defer prepared.FinalizeSession(t.Context())
			path := filepath.Join(d.ProjectRoot, "daemon.db")
			r := occurrenceRecord(t, path, "owner-key")
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { _, err := prepared.Submit(ctx); done <- err }()
			defer func() {
				close(q.release)
				if err := safetyWait(t, ctx, done, "owner finish"); err != nil {
					t.Error(err)
				}
			}()
			safetyWait(t, ctx, q.entered, "parked provider "+phase)
			err := occurrenceLock(ctx, admissionstore.New(path), r, func() error { t.Error("same-occurrence contender entered during provider " + phase); return nil })
			if !errors.Is(err, admissionstore.ErrEffectBusy) {
				t.Fatalf("provider %s lost its occurrence owner: %v", phase, err)
			}
		})
	}
}

func TestServiceJournalEffectSameOccurrenceExclusion(t *testing.T) {
	d, p := newRedispatchFixture(t)
	// This source hook precedes the fixture mutex and the atomic transaction.
	entered, release := make(chan struct{}), make(chan struct{})
	c := p.collaborators
	d.EscalationProvider = &receiptprovider.Escalations{Source: c, Path: filepath.Join(d.ProjectRoot, "daemon.db")}
	c.onResolve = func() { close(entered); <-release }
	prepared := prepareRedispatch(t, d, "owner-key")
	defer prepared.FinalizeSession(t.Context())
	path := filepath.Join(d.ProjectRoot, "daemon.db")
	r := occurrenceRecord(t, path, "owner-key")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := prepared.Submit(ctx); done <- err }()
	defer func() {
		close(release)
		if err := safetyWait(t, ctx, done, "resolution finish"); err != nil {
			t.Error(err)
		}
	}()
	safetyWait(t, ctx, entered, "parked resolution")
	err := occurrenceLock(ctx, admissionstore.New(path), r, func() error { t.Error("same-occurrence contender entered during resolution"); return nil })
	if !errors.Is(err, admissionstore.ErrEffectBusy) {
		t.Fatal("resolution lost its occurrence owner:", err)
	}
}

func subscriptionOwnerFixture(t *testing.T, remote bool) (dispatch.Deps, *collaborators) {
	t.Helper()
	d, probe := newRedispatchFixture(t)
	if !remote {
		return d, probe.collaborators
	}
	p, err := receiptprovider.OpenSettlement(filepath.Join(t.TempDir(), "provider.json"), daemonproto.DispatchPendingEscalation{ID: "pause", TaskID: "task", Revision: "r1", Question: "question", ExecutorName: "engine", CreatedAt: time.Now().UTC(), Options: []string{}, Metadata: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	invoke := func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		return p.Invoke(ctx, method, raw)
	}
	d.Enqueuer = mcp.NewProtocolEnqueuer(invoke, func() []string { return []string{"engine"} })
	d.EscalationProvider = mcp.NewProtocolEscalationProvider(invoke, d.ProjectRoot)
	return d, probe.collaborators
}

func TestRedispatchSubscribeOutsideOccurrenceOwner(t *testing.T) {
	for _, mode := range []string{"local-first", "local-replay", "remote"} {
		t.Run(mode, func(t *testing.T) {
			d, c := subscriptionOwnerFixture(t, mode == "remote")
			if mode == "local-replay" {
				first := prepareRedispatch(t, d, "observer-key")
				if _, err := first.Submit(t.Context()); err != nil {
					t.Fatal(err)
				}
				first.FinalizeSession(t.Context())
			}
			prepared := prepareRedispatch(t, d, "observer-key")
			defer prepared.FinalizeSession(t.Context())
			path := filepath.Join(d.ProjectRoot, "daemon.db")
			r := occurrenceRecord(t, path, "observer-key")
			entered, release := make(chan struct{}), make(chan struct{})
			var subscriptions atomic.Int32
			c.onSubscribe = func() { subscriptions.Add(1); close(entered); <-release }
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { _, err := prepared.Submit(ctx); done <- err }()
			defer func() {
				close(release)
				if err := safetyWait(t, ctx, done, "observer finish"); err != nil {
					t.Error(err)
				}
			}()
			safetyWait(t, ctx, entered, "parked subscription")
			state, err := d.AdmissionJournal.ReadSubmission(ctx, r)
			if err != nil || state.Effects["resolve"].State != "ack" {
				t.Fatalf("subscription preceded successful settlement: %+v %v", state, err)
			}
			if err = occurrenceLock(ctx, admissionstore.New(path), r, func() error { return nil }); err != nil {
				t.Errorf("Subscribe retained occurrence owner: %v", err)
			}
			if subscriptions.Load() != 1 {
				t.Fatal("expected one subscription per successful Submit")
			}
		})
	}
}

func TestRedispatchExplicitAndDefaultKeysUseProviderOwnership(t *testing.T) {
	d, p := newRedispatchFixture(t)
	first := prepareRedispatch(t, d, "")
	defer first.FinalizeSession(t.Context())
	out, err := first.Submit(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// Even a stale paused task snapshot must meet the provider's live reservation.
	p.status = "paused"
	_, err = dispatch.NewService(d).PrepareRedispatch(t.Context(), dispatch.RedispatchInput{TaskID: "task", Model: "model", AdmissionKey: "explicit-key"}, dispatch.ConfigSnapshot{})
	var wire *transport.ProtocolError
	if !errors.As(err, &wire) || wire.Details["error_kind"] != daemonproto.ErrorKindSessionReserved {
		t.Fatal("another key bypassed provider ownership:", err)
	}
	p.receiptProvider().TerminalizeTransferred("task")
	p.status = "paused"
	next := prepareRedispatch(t, d, "explicit-key")
	defer next.FinalizeSession(t.Context())
	path := filepath.Join(d.ProjectRoot, "daemon.db")
	a := occurrenceRecord(t, path, out.AdmissionKey)
	b := occurrenceRecord(t, path, "explicit-key")
	if a.Scope != b.Scope || a.Key == b.Key || a.Run.RunID == b.Run.RunID {
		t.Fatal("explicit and default keys did not create separate admissions")
	}
	if err := occurrenceLock(t.Context(), d.AdmissionJournal, a, func() error {
		return occurrenceLock(t.Context(), admissionstore.New(path), b, func() error { return nil })
	}); expectedOwnerStripe(a.Scope, a.Key) == expectedOwnerStripe(b.Scope, b.Key) {
		if !errors.Is(err, admissionstore.ErrEffectBusy) {
			t.Fatal("colliding admissions lost exclusion:", err)
		}
	} else if err != nil {
		t.Fatal("different-stripe admissions share host owner:", err)
	}
}
