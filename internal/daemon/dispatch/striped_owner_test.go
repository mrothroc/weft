package dispatch_test

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/testutil/receiptprovider"
)

// Independent oracle; key search cannot hang if the production stripe function
// is mutated to ignore the key. No production seam or hash override is needed.
func expectedOwnerStripe(scope, key string) uint64 {
	raw, _ := json.Marshal([]string{"dispatch-lifecycle:v1", scope, key})
	sum := sha256.Sum256(raw)
	return binary.BigEndian.Uint64(sum[:8]) % admissionstore.LifecycleLockStripes
}

func stripeKey(t *testing.T, r admissionstore.Record, same bool) string {
	t.Helper()
	for i := 0; i < 1000000; i++ {
		key := fmt.Sprintf("stripe-key-%d", i)
		if key != r.Key && (expectedOwnerStripe(r.Scope, key) == expectedOwnerStripe(r.Scope, r.Key)) == same {
			return key
		}
	}
	t.Fatal("no stripe key found")
	return ""
}

func stripedService(t *testing.T) (*dispatch.Service, *collaborators, *admissionstore.Store, string) {
	t.Helper()
	d, p := newRedispatchFixture(t)
	c := p.collaborators
	path := filepath.Join(d.ProjectRoot, "daemon.db")
	d.Hydration = &dispatch.DispatchDeps{Lifecycle: c, Hydrator: c}
	d.Enqueuer, d.WorkSessionBeginner, d.EventSubscriber, d.ConsumerLiveness = c, c, c, c
	d.EscalationProvider = &receiptprovider.Escalations{Source: c, Path: path}
	return dispatch.NewService(d), c, d.AdmissionJournal, path
}

func TestRedispatchSameStripe(t *testing.T) {
	shrinkDispatchCleanupGrace(t)
	for _, mode := range []string{"settle", "busy-budget"} {
		t.Run(mode, func(t *testing.T) {
			service, c, journal, path := stripedService(t)
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second) // watchdog only
			defer cancel()
			first, err := service.PrepareRedispatch(ctx, dispatch.RedispatchInput{TaskID: "task-0", Model: "task-0", AdmissionKey: "stripe-first"}, dispatch.ConfigSnapshot{})
			if err != nil {
				t.Fatal(err)
			}
			defer first.FinalizeSession(t.Context())
			a := occurrenceRecord(t, path, "stripe-first")
			key := stripeKey(t, a, true)
			second, err := service.PrepareRedispatch(ctx, dispatch.RedispatchInput{TaskID: "task-1", Model: "task-1", AdmissionKey: key}, dispatch.ConfigSnapshot{})
			if err != nil {
				t.Fatal(err)
			}
			defer second.FinalizeSession(t.Context())
			b := occurrenceRecord(t, path, key)
			if a.Key == b.Key || a.Run.RunID == b.Run.RunID || expectedOwnerStripe(a.Scope, a.Key) != expectedOwnerStripe(b.Scope, b.Key) {
				t.Fatal("fixture lacks distinct persisted same-stripe admissions")
			}
			// Both directions and each occurrence: a collision must exclude, not confuse,
			// owners. This also works when all keys are intentionally mapped to stripe 0.
			for _, pair := range [][2]admissionstore.Record{{a, b}, {b, a}, {a, a}, {b, b}} {
				err := occurrenceLock(ctx, journal, pair[0], func() error {
					err := occurrenceLock(ctx, admissionstore.New(path), pair[1], func() error { t.Error("same-stripe contender entered held owner"); return nil })
					if !errors.Is(err, admissionstore.ErrEffectBusy) {
						t.Errorf("same-stripe exclusion: %v", err)
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			var parked atomic.Bool
			c.onResolve = func() {
				if parked.CompareAndSwap(false, true) {
					close(entered)
					<-release
				}
			}
			type result struct {
				out dispatch.RedispatchOutcome
				err error
			}
			firstDone := make(chan result, 1)
			go func() { out, err := first.Submit(ctx); firstDone <- result{out, err} }()
			defer func() {
				unblock()
				r := safetyWait(t, ctx, firstDone, "first same-stripe settlement")
				if r.err != nil {
					t.Error(r.err)
				}
			}()
			safetyWait(t, ctx, entered, "same-stripe parked resolution")
			if mode == "busy-budget" {
				start := time.Now()
				_, err := second.Submit(ctx) // holder remains parked throughout the real 5 s wait
				t.Logf("same-stripe waiter returned after %s: %v", time.Since(start), err)
				if !errors.Is(err, admissionstore.ErrEffectBusy) || !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
					t.Fatalf("same-stripe budget lost busy/deadline classification: %v", err)
				}
				return
			}
			// The nonblocking ownership probe proves B is excluded while A is parked;
			// successful Submit calls then settle both exact records after release.
			if err := occurrenceLock(ctx, journal, b, func() error { t.Error("parked resolution did not own collision stripe"); return nil }); !errors.Is(err, admissionstore.ErrEffectBusy) {
				t.Fatal("same-stripe probe:", err)
			}
			secondDone := make(chan result, 1)
			started := make(chan struct{})
			go func() { close(started); out, err := second.Submit(ctx); secondDone <- result{out, err} }()
			<-started
			unblock()
			secondResult := safetyWait(t, ctx, secondDone, "second same-stripe settlement")
			if secondResult.err != nil {
				t.Fatal(secondResult.err)
			}
			// Join A here so both results and the fixture ledger are safe to inspect.
			firstResult := safetyWait(t, ctx, firstDone, "first result")
			firstDone <- firstResult // deferred cleanup owns the final join
			for i, r := range []result{firstResult, secondResult} {
				task := fmt.Sprintf("task-%d", i)
				if r.err != nil || r.out.TaskID != task || r.out.Model != task || r.out.SessionID != "session-"+task || r.out.EscalationID != fmt.Sprintf("pause-%d", i) || r.out.Status != "redispatched" {
					t.Fatalf("misattributed outcome %d: %+v %v", i, r.out, r.err)
				}
				record := []admissionstore.Record{a, b}[i]
				if r.out.RunID != record.Run.RunID || r.out.AdmissionKey != record.Key {
					t.Fatalf("wrong persisted occurrence: %+v", r.out)
				}
				state, err := journal.ReadSubmission(ctx, record)
				if err != nil || state.Outcome != "accepted" || state.Effects["resolve"].State != "ack" {
					t.Fatalf("unsettled occurrence %d: %+v %v", i, state, err)
				}
			}
			if len(c.requests) != 2 || len(c.ends) != 0 || c.requests[0].TaskID == c.requests[1].TaskID {
				t.Fatalf("lost/duplicate requests=%+v ends=%v", c.requests, c.ends)
			}
		})
	}
}
