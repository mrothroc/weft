package maintenance

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/internal/testutil/runtimeenv"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func costIndex(t *testing.T, r *Registry) cohortIndex {
	t.Helper()
	root, err := os.OpenRoot(r.directory)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	index, err := readCohortIndex(root)
	if err != nil {
		t.Fatal(err)
	}
	return index
}

func TestM0NestedScopesShareCohort(t *testing.T) {
	runtimeenv.SetRuntimeRoot(t)
	root := t.TempDir()
	ctx := t.Context()
	var finishers []func() error
	for _, role := range []string{"cli-start", "command", "application", "session"} {
		next, finish, err := StartHost(ctx, root, role)
		if err != nil {
			t.Fatal(err)
		}
		ctx = next
		finishers = append(finishers, finish)
	}
	defer func() {
		for i := len(finishers) - 1; i >= 0; i-- {
			if err := finishers[i](); err != nil {
				t.Error(err)
			}
		}
	}()
	lease := ctx.Value(hostCohortKey{}).(*Lease)
	if n := len(costIndex(t, lease.registry).Cohorts); n != 1 {
		t.Fatalf("nested lifetimes created %d durable records, want 1", n)
	}
}

func TestM0NestedScopeLastJoiner(t *testing.T) {
	runtimeenv.SetRuntimeRoot(t)
	root := t.TempDir()
	parent, finishParent, err := StartHost(t.Context(), root, "outer")
	if err != nil {
		t.Fatal(err)
	}
	child, finishChild, err := StartHost(parent, root, "inner")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = finishChild(); _ = finishParent() }()
	lease := parent.Value(hostCohortKey{}).(*Lease)
	if err := finishParent(); err != nil {
		t.Fatal(err)
	}
	if _, ok := costIndex(t, lease.registry).Cohorts[lease.record.ID]; !ok {
		t.Fatal("cohort finished before last joined lifetime")
	}
	release, err := EnterHost(child, root)
	if err != nil {
		t.Fatal(err)
	}
	if err = release(); err != nil {
		t.Fatal(err)
	}
	if _, err = EnterHost(parent, root); err == nil {
		t.Fatal("finished local lifetime admitted work")
	}
	if err = finishChild(); err != nil {
		t.Fatal(err)
	}
	if len(costIndex(t, lease.registry).Cohorts) != 0 {
		t.Fatal("last joiner did not finish cohort")
	}
}

func TestM0NestedScopeFreshIntent(t *testing.T) {
	for _, same := range []bool{false, true} {
		t.Run(map[bool]string{false: "new-root", true: "same-root"}[same], func(t *testing.T) {
			runtimeenv.SetRuntimeRoot(t)
			root := t.TempDir()
			ctx, finish, err := StartHost(t.Context(), root, "outer")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = finish() }()
			lease := ctx.Value(hostCohortKey{}).(*Lease)
			next := t.TempDir()
			if same {
				next = root
			}
			publishCohortIntent(t, lease.registry, Intent{ID: "live-plan", Digest: "digest", Interests: []Interest{{Root: next, Sources: []string{"source"}}}})
			_, _, err = StartHost(ctx, next, "nested")
			requireCohortRefusal(t, err)
		})
	}
}

func TestM0NestedIntakeIsLocal(t *testing.T) {
	runtimeenv.SetRuntimeRoot(t)
	root := t.TempDir()
	outer, finishOuter, err := StartHost(t.Context(), root, "outer")
	if err != nil {
		t.Fatal(err)
	}
	inner, finishInner, err := StartHost(outer, root, "inner")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = finishInner(); _ = finishOuter() }()
	if err = CloseHostIntake(inner); err != nil {
		t.Fatal(err)
	}
	_, err = EnterHost(inner, root)
	requireCohortRefusal(t, err)
	release, err := EnterHost(outer, root)
	if err != nil {
		t.Fatal(err)
	}
	if err = release(); err != nil {
		t.Fatal(err)
	}
}

func TestM0StandaloneEnrollmentFallback(t *testing.T) {
	runtimeenv.SetRuntimeRoot(t)
	for range 2 {
		ctx, finish, err := StartHost(context.Background(), t.TempDir(), "standalone")
		if err != nil {
			t.Fatal(err)
		}
		if len(costIndex(t, ctx.Value(hostCohortKey{}).(*Lease).registry).Cohorts) != 1 {
			t.Fatal("standalone caller did not enroll")
		}
		if err = finish(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestM0MCPSessionReplacementCount(t *testing.T) {
	r, interest, _ := cohortFixture(t)
	replacements := 0
	r.replaced = func() { replacements++ }
	ctx := t.Context()
	var contexts []context.Context
	var finishers []func() error
	for _, role := range []string{"cli-start", "command", "application", "session"} {
		next, finish, err := startHost(ctx, r, interest.Root, role)
		if err != nil {
			t.Fatal(err)
		}
		ctx = next
		contexts = append(contexts, ctx)
		finishers = append(finishers, finish)
	}
	if replacements != 1 {
		t.Fatalf("startup replacements=%d, want 1", replacements)
	}
	lease := ctx.Value(hostCohortKey{}).(*Lease)
	for range 4 {
		done, err := EnterHost(ctx, interest.Root)
		if err != nil {
			t.Fatal(err)
		}
		if replacements != 1 {
			t.Errorf("entry replacements=%d, want 1", replacements)
		}
		record, ok := costIndex(t, r).Cohorts[lease.record.ID]
		if !ok || record.Finished || record.InFlight != 0 || activityCount(t, lease) != 1 {
			t.Error("standard live call lost local or durable evidence")
		}
		if err = done(); err != nil {
			t.Fatal(err)
		}
		if replacements != 1 {
			t.Errorf("release replacements=%d, want 1", replacements)
		}
	}
	if err := finishers[3](); err != nil {
		t.Fatal(err)
	}
	if err := CloseHostIntake(contexts[2]); err != nil {
		t.Fatal(err)
	}
	for i := 2; i >= 0; i-- {
		if err := finishers[i](); err != nil {
			t.Fatal(err)
		}
	}
	if replacements != 2 {
		t.Fatalf("standard session replacements=%d, want 2", replacements)
	}
	if len(costIndex(t, r).Cohorts) != 0 {
		t.Fatal("standard session retained a completed cohort")
	}
	t.Logf("standard session replacements=%d", replacements)
}

func TestM0JoinedFinishOneReplacement(t *testing.T) {
	r, i, _ := cohortFixture(t)
	lease, err := r.Enroll(t.Context(), i, "joined", false, "")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	r.replaced = func() { n++ }
	if err = hostLeaseFinish(lease)(); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("joined zero-flight finish replacements=%d, want 1", n)
	}
}

func TestM0BusyFinishRetainsClosingEvidence(t *testing.T) {
	r, i, _ := cohortFixture(t)
	lease, err := r.Enroll(t.Context(), i, "busy", false, "")
	if err != nil {
		t.Fatal(err)
	}
	release, err := lease.Enter(t.Context(), i)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = release() }()
	changed := make(chan struct{}, 1)
	r.replaced = func() {
		select {
		case changed <- struct{}{}:
		default:
		}
	}
	result := make(chan error, 1)
	go func() { result <- hostLeaseFinish(lease)() }()
	select {
	case <-changed:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	record, ok := costIndex(t, r).Cohorts[lease.record.ID]
	if !ok || record.Finished || !record.Closing || record.InFlight != 0 {
		_ = release()
		<-result
		t.Fatalf("unproven work lost closing evidence: found=%v record=%+v", ok, record)
	}
	if activityCount(t, lease) != 1 {
		t.Error("live local call not retained")
	}
	lock := publishCohortIntent(t, r, Intent{ID: "busy-plan", Digest: "digest", Interests: []Interest{i}})
	requireCohortRefusal(t, lock.CheckQuiescent(t.Context(), Census{Complete: true}))
	select {
	case err := <-result:
		t.Fatalf("finish returned while live: %v", err)
	default:
	}
	if err = release(); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("completed work did not wake finish")
	}
}

func TestM0NoopUpdateStillValidates(t *testing.T) {
	r, _, _ := cohortFixture(t)
	if err := r.update(t.Context(), func(*cohortIndex) error { return nil }); err != nil {
		t.Fatal(err)
	}
	n := 0
	r.replaced = func() { n++ }
	called := false
	if err := r.update(t.Context(), func(*cohortIndex) error { called = true; return nil }); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("no-op skipped validation callback")
	}
	if n != 0 {
		t.Fatalf("identical index replaced %d times", n)
	}
	err := r.update(t.Context(), func(*cohortIndex) error { return refuse("fresh-session", "fresh refusal") })
	requireCohortRefusal(t, err)
	root, err := os.OpenRoot(r.directory)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if err = root.WriteFile("index.json", []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	err = r.update(t.Context(), func(*cohortIndex) error { return errors.New("callback must not precede decoding") })
	requireCohortRefusal(t, err)
}

func TestM0ConcurrentJoinedFinish(t *testing.T) {
	runtimeenv.SetRuntimeRoot(t)
	root := t.TempDir()
	ctx := t.Context()
	var scopes []context.Context
	var finishers []func() error
	for range 4 {
		next, finish, err := StartHost(ctx, root, "joined")
		if err != nil {
			t.Fatal(err)
		}
		ctx = next
		scopes = append(scopes, ctx)
		finishers = append(finishers, finish)
	}
	for _, scope := range scopes {
		if err := CloseHostIntake(scope); err != nil {
			t.Fatal(err)
		}
	}
	start := make(chan struct{})
	errs := make(chan error, len(finishers))
	var joined sync.WaitGroup
	for _, finish := range finishers {
		joined.Go(func() { <-start; errs <- finish() })
	}
	close(start)
	joined.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	if len(costIndex(t, ctx.Value(hostCohortKey{}).(*Lease).registry).Cohorts) != 0 {
		t.Fatal("joined cohort remains")
	}
}

func TestM0NestedNewRootRetainsInterest(t *testing.T) {
	runtimeenv.SetRuntimeRoot(t)
	outer, finishOuter, err := StartHost(t.Context(), t.TempDir(), "outer")
	if err != nil {
		t.Fatal(err)
	}
	next := t.TempDir()
	inner, finishInner, err := StartHost(outer, next, "inner")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = finishInner(); _ = finishOuter() }()
	lease := outer.Value(hostCohortKey{}).(*Lease)
	record := costIndex(t, lease.registry).Cohorts[lease.record.ID]
	if len(record.Interests) != 2 {
		t.Fatalf("new root not retained: %+v", record.Interests)
	}
	done, err := EnterHost(inner, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = done(); err != nil {
		t.Fatal(err)
	}
}

type costWaitingContext struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (c *costWaitingContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func TestM0JoinedLifetimeGateCancellation(t *testing.T) {
	runtimeenv.SetRuntimeRoot(t)
	ctx, finish, err := StartHost(t.Context(), t.TempDir(), "outer")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = finish() }()
	scope := ctx.Value(hostScopeKey{}).(*hostScope)
	if err = scope.lifetime.lock(t.Context()); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	defer cancel()
	observed := &costWaitingContext{Context: canceled, waiting: make(chan struct{})}
	result := make(chan error, 1)
	go func() { result <- scope.release(observed) }()
	select {
	case <-observed.waiting:
		cancel()
	case <-time.After(time.Second):
		cancel()
		scope.lifetime.unlock()
		<-result
		t.Fatal("lifetime gate did not wait cancellably")
	}
	select {
	case err = <-result:
		scope.lifetime.unlock()
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled gate returned %v", err)
		}
	case <-time.After(time.Second):
		scope.lifetime.unlock()
		<-result
		t.Fatal("lifetime gate ignored cancellation")
	}
	lease := scope.lifetime.lease
	record, ok := costIndex(t, lease.registry).Cohorts[lease.record.ID]
	if !ok || record.Finished {
		t.Fatal("canceled lifetime gate certified drain")
	}
}

func TestM0NestedRuntimeChangeDoesNotCreateState(t *testing.T) {
	runtimeenv.SetRuntimeRoot(t)
	root := t.TempDir()
	ctx, finish, err := StartHost(t.Context(), root, "outer")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = finish() }()
	next := filepath.Join(t.TempDir(), "absent-runtime")
	t.Setenv(runtimepath.Env, next)
	_, _, err = StartHost(ctx, root, "nested")
	requireCohortRefusal(t, err)
	if _, err = os.Lstat(next); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused nested runtime created state: %v", err)
	}
}
