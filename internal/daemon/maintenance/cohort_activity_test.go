package maintenance

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func activityLease(t *testing.T) (*Registry, *Lease, Interest, Intent) {
	t.Helper()
	r, i, intent := cohortFixture(t)
	l, err := r.Enroll(t.Context(), i, "activity", false, "")
	if err != nil {
		t.Fatal(err)
	}
	return r, l, i, intent
}

func activityCount(t *testing.T, l *Lease) uint64 {
	t.Helper()
	if err := l.activity.lock(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer l.activity.unlock()
	return l.activity.inFlight
}

func activityEnter(t *testing.T, l *Lease, i Interest) func() error {
	t.Helper()
	done, err := l.Enter(t.Context(), i)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = done() })
	return done
}

func activityWaitRefuses(t *testing.T, l *Lease, combined bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	var err error
	if combined {
		err = l.finishJoined(ctx)
	} else {
		err = l.Wait(ctx)
	}
	if err == nil {
		t.Fatal("live local work was presumed drained")
	}
	if _, ok := costIndex(t, l.registry).Cohorts[l.record.ID]; !ok {
		t.Fatal("live cohort removed")
	}
}

func TestM0LocalActivityFinishRequiresLocalZero(t *testing.T) {
	for _, combined := range []bool{true, false} {
		t.Run(map[bool]string{true: "combined-finish", false: "explicit-close-then-Wait"}[combined], func(t *testing.T) {
			r, l, i, _ := activityLease(t)
			first, second := activityEnter(t, l, i), activityEnter(t, l, i)
			if n := activityCount(t, l); n != 2 {
				t.Errorf("local calls=%d, want 2", n)
			}
			if !combined {
				if err := l.CloseIntake(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			activityWaitRefuses(t, l, combined)
			if err := first(); err != nil {
				t.Fatal(err)
			}
			activityWaitRefuses(t, l, false)
			if err := second(); err != nil {
				t.Fatal(err)
			}
			if err := l.Wait(t.Context()); err != nil {
				t.Fatal(err)
			}
			if len(costIndex(t, r).Cohorts) != 0 {
				t.Fatal("completed cohort retained")
			}
		})
	}
}

func TestM0LocalActivityEnterCloseOrdering(t *testing.T) {
	for _, closeFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "entry-first", true: "close-first"}[closeFirst], func(t *testing.T) {
			_, l, i, _ := activityLease(t)
			if err := l.activity.lock(t.Context()); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			observed := &costWaitingContext{Context: ctx, waiting: make(chan struct{})}
			result := make(chan error, 1)
			var done func() error
			go func() {
				if closeFirst {
					result <- l.CloseIntake(observed)
				} else {
					var err error
					done, err = l.Enter(observed, i)
					result <- err
				}
			}()
			select {
			case <-observed.waiting:
				cancel()
			case err := <-result:
				l.activity.unlock()
				cancel()
				if done != nil {
					_ = done()
				}
				t.Fatalf("operation bypassed shared activity gate: %v", err)
			case <-time.After(time.Second):
				l.activity.unlock()
				cancel()
				<-result
				t.Fatal("operation did not acquire activity gate")
			}
			if err := <-result; !errors.Is(err, context.Canceled) {
				l.activity.unlock()
				t.Fatalf("gate cancellation=%v", err)
			}
			l.activity.unlock()
			if closeFirst {
				if err := l.CloseIntake(t.Context()); err != nil {
					t.Fatal(err)
				}
				_, err := l.Enter(t.Context(), i)
				requireCohortRefusal(t, err)
			} else {
				ctx, finish, err := bindHostScope(t.Context(), l, i.Root)
				if err != nil {
					t.Fatal(err)
				}
				done, err := EnterHost(ctx, i.Root)
				if err != nil {
					t.Fatal(err)
				}
				if activityCount(t, l) != 1 {
					t.Error("host entry did not share local count")
				}
				if err = l.CloseIntake(t.Context()); err != nil {
					t.Fatal(err)
				}
				activityWaitRefuses(t, l, false)
				_ = done()
				if err = finish(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
	t.Run("entry-before-final-close", func(t *testing.T) {
		r, l, _, _ := activityLease(t)
		next := Interest{Root: t.TempDir(), Sources: []string{"next"}}
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		closing := &costWaitingContext{Context: ctx, waiting: make(chan struct{})}
		persisted, closed := make(chan struct{}), make(chan struct{})
		var updates atomic.Int32
		r.persisted = func() {
			switch updates.Add(1) {
			case 1:
				close(persisted)
				select {
				case <-closing.waiting:
				case <-ctx.Done():
				}
			case 2:
				close(closed)
			}
		}
		type admission struct {
			done func() error
			err  error
		}
		entered := make(chan admission, 1)
		go func() { done, err := l.Enter(ctx, next); entered <- admission{done, err} }()
		select {
		case <-persisted:
		case <-ctx.Done():
			t.Fatal("entry did not persist its interest")
		}
		result := make(chan error, 1)
		var joined sync.WaitGroup
		joined.Go(func() { result <- l.finishJoined(closing) })
		admitted := <-entered
		t.Cleanup(func() {
			cancel()
			if admitted.done != nil {
				_ = admitted.done()
			}
			joined.Wait()
		})
		if admitted.err != nil {
			t.Fatal(admitted.err)
		}
		select {
		case <-closed:
		case <-ctx.Done():
			t.Fatal("competing close did not persist")
		}
		if record, ok := costIndex(t, r).Cohorts[l.record.ID]; !ok || record.Finished {
			t.Fatal("close raced uncounted admission")
		}
		select {
		case err := <-result:
			t.Fatalf("close raced live admission: %v", err)
		default:
		}
		if err := admitted.done(); err != nil {
			t.Fatal(err)
		}
		if err := <-result; err != nil {
			t.Fatal(err)
		}
	})

}

func TestM0LocalActivityReleaseOnceAndBounds(t *testing.T) {
	t.Run("once", func(t *testing.T) {
		_, l, i, _ := activityLease(t)
		done := activityEnter(t, l, i)
		if activityCount(t, l) != 1 {
			t.Error("entry did not increment local count")
		}
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				if err := done(); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if activityCount(t, l) != 0 {
			t.Fatal("release did not reach zero once")
		}
		if err := l.finishJoined(t.Context()); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("overflow", func(t *testing.T) {
		_, l, i, _ := activityLease(t)
		l.activity.inFlight = ^uint64(0)
		done, err := l.Enter(t.Context(), i)
		if done != nil {
			_ = done()
		}
		requireCohortRefusal(t, err)
	})
	t.Run("underflow", func(t *testing.T) {
		_, l, i, _ := activityLease(t)
		done := activityEnter(t, l, i)
		l.activity.inFlight = 0
		requireCohortRefusal(t, done())
		requireCohortRefusal(t, l.finishJoined(t.Context()))
	})
}

func TestM0SameRootEntryRechecksFreshIntent(t *testing.T) {
	for _, held := range []bool{false, true} {
		t.Run(map[bool]string{false: "idle", true: "held"}[held], func(t *testing.T) {
			r, l, i, intent := activityLease(t)
			done := activityEnter(t, l, i)
			if !held {
				_ = done()
			}
			if costIndex(t, r).Cohorts[l.record.ID].InFlight != 0 {
				t.Error("entry rewrote legacy count")
			}
			other, err := NewRegistry(r.directory)
			if err != nil {
				t.Fatal(err)
			}
			lock := publishCohortIntent(t, other, intent)
			_, err = l.Enter(t.Context(), i)
			requireCohortRefusal(t, err)
			requireCohortRefusal(t, lock.CheckQuiescent(t.Context(), Census{Complete: true}))
			_ = done()
			if err = l.finishJoined(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

type activityFileWaitingContext struct {
	context.Context
	calls   atomic.Int32
	waiting chan struct{}
}

func (c *activityFileWaitingContext) Done() <-chan struct{} {
	if c.calls.Add(1) == 2 {
		close(c.waiting)
	}
	return c.Context.Done()
}

func TestM0EntryPublishLinearization(t *testing.T) {
	for _, publishFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "entry-first", true: "publish-first"}[publishFirst], func(t *testing.T) {
			r, l, i, intent := activityLease(t)
			root, err := os.OpenRoot(r.directory)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			unlock, err := lockCohortFile(t.Context(), root, "enrollment.lock")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			observed := &activityFileWaitingContext{Context: ctx, waiting: make(chan struct{})}
			result := make(chan error, 1)
			go func() {
				done, e := l.Enter(observed, i)
				if done != nil {
					_ = done()
				}
				result <- e
			}()
			select {
			case <-observed.waiting:
				cancel()
			case e := <-result:
				unlock()
				t.Fatalf("entry escaped enrollment lock: %v", e)
			case <-time.After(time.Second):
				unlock()
				cancel()
				<-result
				t.Fatal("no enrollment wait")
			}
			<-result
			unlock()
			var lock *IntentLock
			if publishFirst {
				lock = publishCohortIntent(t, r, intent)
				_, err = l.Enter(t.Context(), i)
				requireCohortRefusal(t, err)
			} else {
				done := activityEnter(t, l, i)
				if costIndex(t, r).Cohorts[l.record.ID].InFlight != 0 {
					t.Error("live call leaked into durable counter")
				}
				lock = publishCohortIntent(t, r, intent)
				requireCohortRefusal(t, lock.CheckQuiescent(t.Context(), Census{Complete: true}))
				_ = done()
			}
			if err = l.finishJoined(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err = lock.CheckQuiescent(t.Context(), Census{Complete: true}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestM0DynamicEntryPersistsExactInterest(t *testing.T) {
	for _, kind := range []string{"new-root", "source", "unclassified", "alias"} {
		t.Run(kind, func(t *testing.T) {
			r, l, i, _ := activityLease(t)
			next := Interest{Root: t.TempDir(), Sources: []string{"next"}}
			switch kind {
			case "source":
				next.Root = i.Root
			case "unclassified":
				next = Interest{Root: i.Root}
			case "alias":
				next.Root = i.Root
				next.Aliases = []string{t.TempDir()}
			}
			n := 0
			r.replaced = func() { n++ }
			done := activityEnter(t, l, next)
			if n != 1 {
				t.Errorf("new interest replacements=%d, want 1", n)
			}
			if err := done(); err != nil {
				t.Fatal(err)
			}
			done = activityEnter(t, l, next)
			_ = done()
			if n != 1 {
				t.Errorf("identical interest/release added writes: %d", n)
			}
			stored := costIndex(t, r).Cohorts[l.record.ID]
			normal, err := normalizeInterest(next)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, have := range stored.Interests {
				if have.Root == normal.Root && slices.Equal(have.Aliases, normal.Aliases) && slices.Equal(have.Sources, normal.Sources) {
					found = true
				}
			}
			if !found {
				t.Fatal("dynamic interest not retained after release")
			}
			target := normal
			if len(target.Sources) == 0 {
				target.Sources = []string{"target"}
			}
			lock := publishCohortIntent(t, r, Intent{ID: "dynamic", Digest: "digest", Interests: []Interest{target}})
			requireCohortRefusal(t, lock.CheckQuiescent(t.Context(), Census{Complete: true}))
		})
	}
}

func TestM0EntryAndFinishValidateDurableEvidence(t *testing.T) {
	for _, kind := range []string{"corrupt", "nonce", "birth", "missing", "legacy-positive"} {
		t.Run(kind, func(t *testing.T) {
			r, l, i, _ := activityLease(t)
			if kind == "corrupt" {
				if err := os.WriteFile(filepath.Join(r.directory, "index.json"), []byte("broken"), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := r.update(t.Context(), func(index *cohortIndex) error {
					record := index.Cohorts[l.record.ID]
					switch kind {
					case "nonce":
						record.Nonce = "foreign"
					case "birth":
						record.Identity.StartedAt = record.Identity.StartedAt.Add(-time.Hour)
					case "missing":
						delete(index.Cohorts, l.record.ID)
						return nil
					case "legacy-positive":
						record.InFlight = 1
					}
					index.Cohorts[l.record.ID] = record
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			done, err := l.Enter(t.Context(), i)
			if done != nil {
				_ = done()
			}
			requireCohortRefusal(t, err)
			if kind == "corrupt" {
				called := false
				err = r.WithStart(t.Context(), i, "corrupt-probe", func(context.Context) error { called = true; return nil })
				if called {
					t.Error("corrupt index admitted a new effect")
				}
				requireCohortRefusal(t, err)
			}
			requireCohortRefusal(t, l.finishJoined(t.Context()))
			if !l.activity.needsDurability {
				t.Error("failed durable validation did not retain repair obligation")
			}
		})
	}
}

func TestM0ClosingFailureNeverReopensIntake(t *testing.T) {
	for _, postRename := range []bool{false, true} {
		t.Run(map[bool]string{false: "restore-live", true: "after-rename"}[postRename], func(t *testing.T) {
			r, l, i, _ := activityLease(t)
			root, err := os.OpenRoot(r.directory)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			saved, err := root.ReadFile("index.json")
			if err != nil {
				t.Fatal(err)
			}
			fault := errors.New("directory durability unavailable")
			if postRename {
				r.beforeDirectorySync = func() error { return fault }
			} else {
				if err = root.WriteFile("index.json", []byte("broken"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err = l.CloseIntake(t.Context()); err == nil {
				t.Fatal("close fault not reached")
			}
			r.beforeDirectorySync = nil
			if !postRename {
				if err = root.WriteFile("index.json", saved, 0600); err != nil {
					t.Fatal(err)
				}
			}
			done, err := l.Enter(t.Context(), i)
			if done != nil {
				_ = done()
			}
			requireCohortRefusal(t, err)
			if err = l.CloseIntake(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err = l.Wait(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestM0NewInterestDurabilityFailureAdmitsNoCall(t *testing.T) {
	for _, join := range []bool{false, true} {
		t.Run(map[bool]string{false: "entry", true: "joined-lifetime"}[join], func(t *testing.T) {
			r, l, _, _ := activityLease(t)
			next := Interest{Root: t.TempDir(), Sources: []string{"next"}}
			ctx, _, err := bindHostScope(t.Context(), l, l.record.Interests[0].Root)
			if err != nil {
				t.Fatal(err)
			}
			scope := ctx.Value(hostScopeKey{}).(*hostScope)
			fault := errors.New("directory durability unavailable")
			failed := true
			attempts, confirmed := 0, 0
			var trace []string
			r.replaced = func() { trace = append(trace, "rename") }
			r.beforeDirectorySync = func() error {
				attempts++
				if failed {
					return fault
				}
				return nil
			}
			r.persisted = func() {
				confirmed++
				trace = append(trace, "durable")
				if l.activity.inFlight != 0 {
					t.Error("local admission preceded durability")
				}
			}
			attempt := func(handle *Lease) error {
				if join {
					_, finish, e := joinHostScope(ctx, scope, r, next.Root)
					if e == nil {
						trace = append(trace, "effect")
						return finish()
					}
					return e
				}
				done, e := handle.Enter(t.Context(), next)
				if e == nil {
					trace = append(trace, "effect")
					return done()
				}
				return e
			}
			for range 2 {
				if e := attempt(l); !errors.Is(e, fault) {
					t.Fatalf("identical retry bypassed durability fault: %v", e)
				}
				record, ok := costIndex(t, r).Cohorts[l.record.ID]
				if !ok || record.Finished || record.InFlight != 0 || record.Nonce != l.record.Nonce {
					t.Fatal("failed interest lost unfinished evidence")
				}
				want := next
				if join {
					want = Interest{Root: next.Root}
				}
				want, e := normalizeInterest(want)
				if e != nil {
					t.Fatal(e)
				}
				visible := false
				for _, have := range record.Interests {
					if have.Root == want.Root && slices.Equal(have.Aliases, want.Aliases) && slices.Equal(have.Sources, want.Sources) {
						visible = true
					}
				}
				if !visible {
					t.Fatal("failed interest was not readable before identical retry")
				}
			}
			if attempts != 2 || confirmed != 0 || activityCount(t, l) != 0 || scope.lifetime.refs != 1 {
				t.Fatalf("failed retry admitted work: attempts=%d confirmations=%d refs=%d", attempts, confirmed, scope.lifetime.refs)
			}
			copyLease := *l
			if !copyLease.activity.needsDurability {
				t.Fatal("repair obligation not shared")
			}
			failed = false
			if e := attempt(&copyLease); e != nil {
				t.Fatal(e)
			}
			if confirmed != 1 || l.activity.needsDurability || !slices.Equal(trace, []string{"rename", "rename", "rename", "durable", "effect"}) {
				t.Fatalf("no new durability acknowledgment before effect: %v", trace)
			}
			if e := attempt(l); e != nil {
				t.Fatal(e)
			}
			if attempts != 3 {
				t.Fatal("clean identical retry replaced index")
			}
		})
	}
}

func TestM0ActivityStateCannotBeReconstructed(t *testing.T) {
	r, l, i, _ := activityLease(t)
	missing := &Lease{registry: r, record: l.record}
	done, err := missing.Enter(t.Context(), i)
	if done != nil {
		_ = done()
	}
	requireCohortRefusal(t, err)
	requireCohortRefusal(t, missing.finishJoined(t.Context()))
	done = activityEnter(t, l, i)
	copyLease := *l
	if activityCount(t, &copyLease) != 1 {
		t.Error("copied lease lost local activity")
	}
	activityWaitRefuses(t, &copyLease, true)
	_ = done()
	if err = copyLease.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestM0LegacyAndLocalCohortReadersFailClosed(t *testing.T) {
	for _, state := range []string{"live-zero", "closing-zero", "legacy-positive", "finished-positive", "finished-pending", "finished-zero"} {
		t.Run(state, func(t *testing.T) {
			r, l, i, intent := activityLease(t)
			done := activityEnter(t, l, i)
			if costIndex(t, r).Cohorts[l.record.ID].InFlight != 0 {
				t.Error("new admission rewrote legacy count")
			}
			_ = done()
			lock := publishCohortIntent(t, r, intent)
			root, err := os.OpenRoot(r.directory)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			index := costIndex(t, r)
			record := index.Cohorts[l.record.ID]
			switch state {
			case "closing-zero":
				record.Closing = true
			case "legacy-positive":
				record.InFlight = 1
			case "finished-positive":
				record.Closing = true
				record.Finished = true
				record.InFlight = 1
			case "finished-pending":
				record.Closing = true
				record.Finished = true
				record.Pending = true
			case "finished-zero":
				record.Closing = true
				record.Finished = true
			}
			index.Cohorts[record.ID] = record
			body, err := json.Marshal(index)
			if err != nil {
				t.Fatal(err)
			}
			if err = root.WriteFile("index.json", body, 0600); err != nil {
				t.Fatal(err)
			}
			if state == "finished-zero" {
				if _, err = readCohortIndex(root); err != nil {
					t.Fatal(err)
				}
				requireCohortRefusal(t, lock.CheckQuiescent(t.Context(), Census{}))
				if err = lock.CheckQuiescent(t.Context(), Census{Complete: true}); err != nil {
					t.Fatal(err)
				}
				if len(costIndex(t, r).Cohorts) != 0 {
					t.Fatal("coherent finished row was not removed")
				}
				return
			}
			requireCohortRefusal(t, lock.CheckQuiescent(t.Context(), Census{Complete: true}))
			if record.Finished {
				_, err = readCohortIndex(root)
				requireCohortRefusal(t, err)
			} else if record.Finished && record.InFlight == 0 && !record.Pending {
				t.Fatal("old predicate cleared unfinished evidence")
			}
		})
	}
}
