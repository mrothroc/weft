//go:build darwin || linux

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/testutil/fixturephase"
	"wefthq.dev/weft/core/testutil/workspacerecordfake"
)

// The nonce is attached only by the delegating reconciler. Ordinary recording
// contexts, including callbacks admitted before the fence, never receive it.
type hardeningResultKey struct{}
type hardeningResultNonce [1]byte

type hardeningResultState struct {
	mu                                            sync.Mutex
	t                                             *testing.T
	target                                        bool
	fence, injected, entry, frontierAfter, joined bool
	ordinarySuccess, engines, completes, failures int
	ref                                           executor.LeaseRef
	ws                                            *executor.Workspace
	scoped                                        *leaseWorkspaceProvisioner
	nonce                                         *hardeningResultNonce
	initial, failed, frontier, release            chan struct{}
	initialOnce, failedOnce, frontierOnce         sync.Once
	result                                        *executor.WorkspaceResultRef
	epoch                                         uint64
	outcome                                       *hardeningOutcomeCase
	renewalAccepted, renewalLastNanos             atomic.Int64
}

func (s *hardeningResultState) hooks(ref executor.LeaseRef) workspacerecordfake.Hooks {
	s.mu.Lock()
	s.ref = ref
	s.mu.Unlock()
	return workspacerecordfake.Hooks{Before: s.before, After: s.after}
}
func (s *hardeningResultState) before(call workspacerecordfake.Call) context.Context {
	s.mu.Lock()
	if s.ws == nil {
		s.ws = call.Workspace
	}
	sameWorkspace := s.ws == call.Workspace
	fenced := s.fence
	genuine := call.Context.Value(hardeningResultKey{}) == s.nonce
	entry, p := s.entry, s.scoped
	s.mu.Unlock()
	if !fenced {
		return nil
	}
	if !genuine {
		expired, cancel := context.WithDeadline(call.Context, time.Unix(1, 0))
		cancel()
		return expired
	}
	// These private facts distinguish the actual runner frontier from a callback
	// carrying a copied context. Do not hold metadata locks over recorder I/O.
	p.observer.mu.Lock()
	sub := p.observer.subscriptions[call.Lease]
	valid := entry && sub != nil && sub.closing && sub.repair && !sub.deciding && sub.frontier != nil && sub.frontierContext.Value(hardeningResultKey{}) == s.nonce
	var epoch uint64
	if valid {
		valid = sub.frontier.reply.ServerTime.Equal(call.Anchor)
		epoch = sub.frontier.epoch
	}
	p.observer.mu.Unlock()
	s.mu.Lock()
	valid = valid && sameWorkspace && call.Lease == s.ref
	s.epoch = epoch
	s.mu.Unlock()
	if !valid {
		s.t.Error("recording did not belong to the genuine reconciliation frontier")
	}
	s.frontierOnce.Do(func() { close(s.frontier) })
	select {
	case <-s.release:
	case <-call.Context.Done():
		s.t.Error("reconciliation frontier expired before release")
	}
	return nil
}
func (s *hardeningResultState) after(call workspacerecordfake.Call, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		s.initialOnce.Do(func() { close(s.initial) })
		if s.injected {
			if call.Context.Value(hardeningResultKey{}) == s.nonce {
				s.frontierAfter = true
			} else {
				s.ordinarySuccess++
				s.t.Error("ordinary recording repaired the fenced stale marker")
			}
		}
	} else if s.fence && !s.injected {
		if !errors.Is(err, context.DeadlineExceeded) || !executor.WorktreeRecordActivityStale(call.Workspace.RootDir) {
			s.t.Error("injected physical recording failure did not latch staleness")
		}
		s.injected = true
		s.failedOnce.Do(func() { close(s.failed) })
	}
}

type hardeningResultSpy struct {
	state *hardeningResultState
	real  executor.WorkspaceResultReconciler
}

func (s hardeningResultSpy) ReconcileWorkspaceResult(ctx context.Context, ws *executor.Workspace, ref executor.LeaseRef) error {
	p := s.state
	p.mu.Lock()
	if p.entry {
		p.t.Error("runner reconciled the acquisition more than once")
	}
	p.entry = true
	valid := !p.target || (p.injected && p.ordinarySuccess == 0 && executor.WorktreeRecordActivityStale(ws.RootDir))
	valid = valid && ws == p.ws && ref == p.ref
	p.mu.Unlock()
	if !valid {
		return errors.New("reconciliation entry did not observe the fenced stale workspace")
	}
	if err := p.scoped.handle.Check(); err != nil {
		return err
	}
	err := s.real.ReconcileWorkspaceResult(context.WithValue(ctx, hardeningResultKey{}, p.nonce), ws, ref)
	if err != nil {
		return err
	}
	p.scoped.mu.Lock()
	readiness := p.scoped.readiness
	p.scoped.mu.Unlock()
	if readiness == nil {
		return errors.New("delegated reconciliation did not capture a frontier")
	}
	sub := readiness.subscription
	p.scoped.observer.mu.Lock()
	persisted := sub.frontier != nil && sub.persisted == sub.frontier.epoch && sub.err == nil && !sub.working
	p.scoped.observer.mu.Unlock()
	if p.target {
		select {
		case <-sub.done:
		default:
			return errors.New("reconciliation returned before subscription joined")
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.target && (!p.frontierAfter || !persisted || executor.WorktreeRecordActivityStale(ws.RootDir)) {
		return errors.New("reconciliation returned without durable frontier repair")
	}
	p.joined = true
	return nil
}

type hardeningResultReporter struct {
	*hardeningClient
	state *hardeningResultState
}

func (r hardeningResultReporter) Complete(ctx context.Context, token string, result executor.RunResult) error {
	s := r.state
	s.mu.Lock()
	s.completes++
	valid := s.joined && result.WorkspaceResultRef != nil && !executor.WorktreeRecordActivityStale(s.ws.RootDir)
	if result.WorkspaceResultRef != nil {
		copy := *result.WorkspaceResultRef
		s.result = &copy
	}
	s.mu.Unlock()
	if !valid {
		return errors.New("result readiness preceded reconciliation join")
	}
	return r.hardeningClient.Complete(ctx, token, result)
}
func (r hardeningResultReporter) Fail(ctx context.Context, token, reason string) error {
	r.state.mu.Lock()
	r.state.failures++
	r.state.mu.Unlock()
	return r.hardeningClient.Fail(ctx, token, reason)
}
func (r hardeningResultReporter) Escalate(ctx context.Context, token string, event executor.EscalationEvent) error {
	r.state.mu.Lock()
	r.state.failures++
	r.state.mu.Unlock()
	return r.hardeningClient.Escalate(ctx, token, event)
}

func (r hardeningResultReporter) ReportLeaseLoss(ctx context.Context, loss executor.LeaseLoss) error {
	c := r.state.outcome
	if c != nil {
		c.lossReports.Add(1)
	}
	err := r.hardeningClient.ReportLeaseLoss(ctx, loss)
	if c != nil && err == nil {
		c.lossAccepted.Add(1)
	}
	return err
}

type hardeningResultEngine struct {
	state  *hardeningResultState
	engine hardeningCoreEngine
}

func (e hardeningResultEngine) Execute(ctx context.Context, lease executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	hardeningCoreAwait(e.state.t, e.state.initial)
	e.state.mu.Lock()
	e.state.engines++
	e.state.mu.Unlock()
	out, err := e.engine.Execute(ctx, lease, ws)
	if err != nil {
		return out, err
	}
	if err := hardeningWriteFile(filepath.Join(ws.RootDir, "answer.txt"), []byte("retained result\n"), 0600); err != nil {
		return out, err
	}
	if err := hardeningResultGit(ctx, ws.RootDir, "add", "answer.txt"); err != nil {
		return out, err
	}
	return out, hardeningResultGit(ctx, ws.RootDir, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "result")
}
func hardeningResultGit(ctx context.Context, root string, args ...string) error {
	//nolint:gosec // G702: fixed Git program; root is a test-owned source repository or managed workspace, argv comes from fixture calls, and no shell is used.
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root, "-c", "core.hooksPath=/dev/null"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("private result git: %w: %s", err, out)
	}
	return nil
}

func TestWorkerHardeningResultCompanion(t *testing.T) {
	if os.Getenv("GO_WORKER_HARDENING_ACTIVE") != "1" {
		t.Skip("parent-activated companion")
	}
	hardeningCoreBootstrap(t)
	arm, root := os.Getenv("GO_WORKER_HARDENING_CASE"), os.Getenv("WEFT_PROJECT_ROOT")
	if arm != "C/Workflow" && arm != "C/Flat" && arm != "D/after" && arm != "D/before" {
		t.Fatal("unbound result companion arm")
	}
	hardeningResultRun(t, root, arm)
}

func hardeningResultRun(t *testing.T, root, arm string) {
	joins := newHardeningClientJoins(t)
	defer hardeningCorePhase(t, "scenario")()
	var ordering *hardeningOutcomeCase
	if strings.HasPrefix(arm, "D/") {
		ordering = newHardeningOutcomeCase(t, arm == "D/before")
	}
	source, pool := filepath.Join(root, "result-source"), filepath.Join(root, "result-pool")
	files, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = files.Close() }() // Root close is cleanup; mkdir/write results are checked.
	for _, name := range []string{"result-source", "result-pool"} {
		if err := files.Mkdir(name, 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(root, "absent-gitconfig"))
	if err := hardeningResultGit(t.Context(), source, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	if err := hardeningWriteFile(filepath.Join(source, "answer.txt"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "answer.txt"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "base"}} {
		if err := hardeningResultGit(t.Context(), source, args...); err != nil {
			t.Fatal(err)
		}
	}
	oracle := hardeningCoreOracle(t, root)
	clients := make([]*hardeningClient, 8)
	loops := make([]*WorkerLoop, 8)
	handles := make([]*LeaseHandle, 8)
	leases := make([]*executor.TaskLease, 8)
	states := make([]*hardeningResultState, 8)
	bodyContexts := make([]context.Context, 8)
	runners := make([]func() error, 8)
	releases := make([]chan struct{}, 8)
	outcomes := make([]chan error, 8)
	entered := make(chan string, 8)
	returned := make(chan hardeningResultExit, 8)
	var renewals atomic.Uint32
	// Controller epochs, rather than the RPC receipt, witness accepted renewal.
	snapshot := func() []uint64 {
		epochs := make([]uint64, 8)
		for i := 1; i < 8; i++ {
			c := handles[i].renewal
			c.mu.Lock()
			epochs[i] = c.epoch
			active := c.now().Before(c.deadline)
			c.mu.Unlock()
			if !active || handles[i].Check() != nil {
				t.Error("peer lost confirmed renewal authority during reconciliation")
			}
		}
		return epochs
	}
	waitPeers := func(before []uint64) {
		watchdog := time.NewTimer(30 * time.Second)
		defer watchdog.Stop() // Hang watchdog only; accepted epochs order progress.
		for {
			current := snapshot()
			done := true
			for i := 1; i < 8; i++ {
				done = done && current[i] >= before[i]+2
			}
			if done {
				return
			}
			select {
			case <-watchdog.C:
				t.Fatal("peer renewals did not advance while target recording was fenced")
			default:
				runtime.Gosched()
			}
		}
	}
	for i := range 8 {
		s := &hardeningResultState{t: t, target: i == 0 && ordering == nil, nonce: &hardeningResultNonce{}, initial: make(chan struct{}), failed: make(chan struct{}), frontier: make(chan struct{}), release: make(chan struct{})}
		states[i] = s
		if ordering != nil && i == 0 {
			s.outcome = ordering
		}
		releases[i] = make(chan struct{})
		outcomes[i] = make(chan error, 1)
		t.Cleanup(func() {
			select {
			case <-releases[i]:
			default:
				close(releases[i])
			}
			select {
			case <-s.release:
			default:
				close(s.release)
			}
		})
		client := newHardeningClient(t, joins)
		clients[i] = client
		client.renewalHook = func(_ LeaseRenewal, err error) {
			if err == nil {
				renewals.Add(1)
				s.renewalAccepted.Add(1)
				s.renewalLastNanos.Store(time.Now().UnixNano())
			} else if strings.Contains(err.Error(), "INTERNAL") {
				t.Error("native result renewal escaped as INTERNAL", err)
			}
		}
		identity := hardeningCoreIdentity(i, root)
		registered, err := client.Register(t.Context(), identity)
		if err != nil || !registered.Accepted {
			t.Fatal("native result registration refused", err)
		}
		provider, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: pool, SourceRoot: source})
		if err != nil {
			t.Fatal(err)
		}
		managed, ok := provider.(executor.LeaseWorkspaceProvisioner)
		if !ok {
			t.Fatal("managed recorder missing")
		}
		recording := workspacerecordfake.New(managed, s.hooks)
		engine := hardeningResultEngine{s, hardeningCoreEngine{entered: entered, release: releases[i], probe: hardeningProcessProbe{client}}}
		factory := func(name string) (executor.RuntimeEngine, error) {
			if !slices.Contains(identity.Engines, name) {
				return nil, errors.New("result engine inventory mismatch")
			}
			return engine, nil
		}
		gates := resultReconcileGates{run: func() {
			if ordering != nil {
				if i == 0 && ordering.before {
					ordering.parkGate(t, s.scoped.handle.Context())
				}
				return
			}
			if !s.target {
				return
			}
			s.mu.Lock()
			s.fence = true
			s.mu.Unlock()
			hardeningCoreAwait(t, s.failed)
			waitPeers(snapshot())
		}}
		reporter := hardeningResultReporter{client, s}
		loops[i] = NewWorkerLoop(client, reporter, client, factory, recording, gates, identity, 1, time.Millisecond, 250*time.Millisecond)
		if ordering != nil {
			loops[i].SetLeaseLossObserver(func(loss executor.LeaseLoss, phase string) {
				if i != 0 {
					t.Error(ordering.peerLossDiagnostic(i, loss, phase))
				}
				ordering.observe(phase)
			})
		}
	}
	// The same private carrier as the fix's tests exposes the scoped reconciler;
	// real controllers and native provider calls remain authoritative.
	phaseEpoch := time.Now()
	for _, i := range []int{0, 3, 1, 4, 2, 5, 6, 7} {
		client, s := clients[i], states[i]
		lease, err := client.LeaseTask(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if oracle[lease.TaskID] != lease.RequiredEngine || !slices.Contains(loops[i].identity.Engines, lease.RequiredEngine) {
			t.Fatal("result grant violates independent engine inventory")
		}
		if (lease.Workflow != nil) != (arm == "C/Workflow" || ordering != nil) {
			t.Fatal("native result lease selected the wrong runner")
		}
		var release func()
		if ordering != nil {
			release = func() { ordering.permits[i].Add(1) }
		}
		captured, h, err := loops[i].captureExecution(t.Context(), lease, release)
		if err != nil {
			t.Fatal(err)
		}
		handles[i], leases[i] = h, captured
		t.Cleanup(func() { loops[i].retireExecution(h) })
		if err := startRunLeaseRenewal(h, client, lease.LeaseTimeout, fixturephase.Cadence, nil); err != nil {
			t.Fatal(err)
		}
		// The controller's own native cadence continues while other bodies provision.
		target := fixturephase.Next(phaseEpoch.Add(fixturephase.Offset(fixturephase.Cadence, i, len(runners))), fixturephase.Cadence, time.Now())
		stop := hardeningResultCadence(t, h, arm, i, target)
		t.Cleanup(stop)
		scoped, p := scopeRunWorkspace(loops[i].provisioner, h)
		if p == nil {
			t.Fatal("scoped recorder missing")
		}
		s.scoped = p
		spy := hardeningResultSpy{s, scoped.(executor.WorkspaceResultReconciler)}
		wrapped := executor.PreserveWorkspaceResultReconciler(scoped, spy)
		config := RunOnceConfig{Reporter: loops[i].reporter}
		if ordering != nil && i == 0 {
			config.Checkpoints = hardeningOutcomeCheckpoints{ordering.checkpoints, ordering}
		}
		deps, err := bindRunReporting(config, h, wrapped, 1, "workspace_result")
		if err != nil {
			t.Fatal(err)
		}
		ctx := executor.WithRunEventSession(h.Context(), deps.session)
		bodyContexts[i] = ctx
		body := hardeningResultBody(loops[i], p, deps)
		runners[i] = func() error { return hardeningRunResultBody(ctx, body, captured) }
	}
	for i := range 8 {
		go func() {
			err := runners[i]()
			returned <- hardeningResultExit{Worker: i, Err: err, BodyErr: bodyContexts[i].Err(), BodyCause: context.Cause(bodyContexts[i]), RenewalDiagnostic: hardeningRenewalDiagnostic(handles[i], states[i])}
			outcomes[i] <- err
		}()
	}
	// Engine receipts open this barrier. Body exits are observed concurrently,
	// so a refused bootstrap cannot be hidden behind the hang watchdog.
	cohortCtx, cancelCohort := context.WithTimeout(t.Context(), 30*time.Second)
	cohortErr := hardeningResultCohort(cohortCtx, oracle, entered, returned)
	cancelCohort()
	if cohortErr != nil {
		t.Fatal(cohortErr)
	}

	if ordering != nil {
		hardeningRunOutcomeCase(t, root, arm, ordering, clients, loops, handles, leases, states, releases, outcomes, snapshot, waitPeers)
		completed := 8
		if ordering.before {
			completed = 7
		}
		hardeningCoreReceipt(t, arm, root, completed, int(renewals.Load()))
		return
	}
	close(releases[0])
	// A mutant must return before the missing-entry assertion. The watchdog only
	// reports hangs; neither it nor teardown is the reconciliation oracle.
	select {
	case <-states[0].frontier:
		frontierRelease := hardeningCorePhase(t, "frontier-to-release")
		waitPeers(snapshot())
		close(states[0].release)
		frontierRelease()
	case err := <-outcomes[0]:
		states[0].mu.Lock()
		entry := states[0].entry
		states[0].mu.Unlock()
		if !entry {
			t.Fatalf("%s runner omitted reconciliation entry: %s", strings.ToLower(strings.TrimPrefix(arm, "C/")), hardeningCauseChain(err))
		}
		t.Fatalf("runner returned without genuine repair frontier: %s", hardeningCauseChain(err))
	case <-time.After(30 * time.Second):
		t.Fatal("hang watchdog: target runner did not reach reconciliation frontier")
	}
	if err := hardeningCoreAwait(t, outcomes[0]); err != nil {
		t.Fatalf("target reconciliation body failed: %s", hardeningCauseChain(err))
	}
	loops[0].retireExecution(handles[0])
	for i := 1; i < 8; i++ {
		close(releases[i])
	}
	for i := 1; i < 8; i++ {
		if err := hardeningCoreAwait(t, outcomes[i]); err != nil {
			t.Fatalf("peer result body failed: %s", hardeningCauseChain(err))
		}
		loops[i].retireExecution(handles[i])
	}
	type certificate struct {
		TaskID                       string
		Ref                          *executor.WorkspaceResultRef
		Engines, Completes, Failures int
	}
	ledger := struct {
		Runner                                 string
		Certificates                           []certificate
		Injected, Entry, FrontierAfter, Joined bool
		OrdinarySuccess                        int
		FrontierEpoch                          uint64
	}{Runner: arm}
	for i, s := range states {
		s.mu.Lock()
		if s.engines != 1 || s.completes != 1 || s.failures != 0 || s.result == nil || !s.joined {
			t.Error("result acquisition did not settle exactly once with retained evidence")
		}
		ledger.Certificates = append(ledger.Certificates, certificate{leases[i].TaskID, s.result, s.engines, s.completes, s.failures})
		s.mu.Unlock()
	}
	s := states[0]
	s.mu.Lock()
	ledger.Injected, ledger.Entry, ledger.FrontierAfter, ledger.Joined, ledger.OrdinarySuccess, ledger.FrontierEpoch = s.injected, s.entry, s.frontierAfter, s.joined, s.ordinarySuccess, s.epoch
	s.mu.Unlock()
	data, err := json.Marshal(ledger)
	if err != nil {
		t.Fatal(err)
	}
	if err := hardeningWriteFile(filepath.Join(root, "result-ledger.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	hardeningCoreReceipt(t, arm, root, 8, int(renewals.Load()))
}

type hardeningResultExit struct {
	Worker int
	Err    error
	// BodyErr and BodyCause capture context.Err and context.Cause of the body
	// context at return, so a loss can say whether its cancellation was
	// published. Nil means the context carried neither.
	BodyErr   error
	BodyCause error
	// RenewalDiagnostic is the locally observed renewal state for this worker,
	// rendered at exit; empty when the carrier cannot observe it.
	RenewalDiagnostic string
}

func hardeningResultCadence(t *testing.T, h *LeaseHandle, arm string, index int, target time.Time) func() {
	ctx, cancel := context.WithCancel(h.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if fixturephase.Wait(ctx, target) != nil {
			return
		}
		ticker := time.NewTicker(fixturephase.Cadence)
		defer ticker.Stop()
		var first fixturephase.First
		first.Schedule(target)
		for h.Active() {
			first.Observe(t.Log, arm, "renewal", index)
			if signalRunLeaseRenewal(h, nil) != nil {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return func() {
		cancel()
		select {
		case <-done:
		case <-time.After(executor.TerminalDrainBudget):
		}
	}
}

func hardeningResultCohort(ctx context.Context, expected map[string]string, entered <-chan string, returned <-chan hardeningResultExit) error {
	seen := make(map[string]bool)
	exited := func(result hardeningResultExit) error {
		if result.Err != nil {
			diagnostics := make([]string, 0, 3)
			if details := hardeningResultGitDiagnostics(result.Err); details != "" {
				diagnostics = append(diagnostics, details)
			}
			if details := hardeningLeaseLossDiagnostic(result.Err, result.BodyErr, result.BodyCause); details != "" {
				diagnostics = append(diagnostics, details)
			}
			if result.RenewalDiagnostic != "" {
				diagnostics = append(diagnostics, result.RenewalDiagnostic)
			}
			if len(diagnostics) == 0 {
				return fmt.Errorf("result worker %d returned before cohort barrier: %w", result.Worker, result.Err)
			}
			return fmt.Errorf("result worker %d returned before cohort barrier: %w; %s", result.Worker, result.Err, strings.Join(diagnostics, "; "))
		}
		return fmt.Errorf("result worker %d returned before cohort barrier without a live engine", result.Worker)
	}
	for len(seen) < len(expected) {
		select {
		case result := <-returned:
			return exited(result)
		case id := <-entered:
			if _, ok := expected[id]; !ok || seen[id] {
				return errors.New("result engine cohort contained an unknown or duplicate task")
			}
			seen[id] = true
		case <-ctx.Done():
			return fmt.Errorf("hang watchdog: result engine cohort incomplete (%d/%d): %w", len(seen), len(expected), context.Cause(ctx))
		}
	}
	select {
	case result := <-returned:
		return exited(result)
	default:
		return nil
	}
}

func TestWorkerHardeningResultCohort(t *testing.T) {
	expected := make(map[string]string)
	entered := make(chan string, 8)
	returned := make(chan hardeningResultExit, 1)
	for i := range 8 {
		id := fmt.Sprintf("cohort-%d", i)
		expected[id] = "fixture"
		entered <- id
	}
	if err := hardeningResultCohort(t.Context(), expected, entered, returned); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("entry requires claim acknowledgment")
	returned <- hardeningResultExit{Worker: 3, Err: cause}
	if err := hardeningResultCohort(t.Context(), expected, entered, returned); !errors.Is(err, cause) {
		t.Fatalf("cohort discarded early worker exit: %v", err)
	}
	entered <- "unknown"
	if err := hardeningResultCohort(t.Context(), expected, entered, returned); err == nil {
		t.Fatal("cohort accepted an unknown task")
	}
}

// hardeningLeaseLossCause is a distinctive wrapped cause so the formatting test
// can prove both its text and its dynamic type survive the diagnostic.
type hardeningLeaseLossCause struct{ field string }

func (c *hardeningLeaseLossCause) Error() string { return "distinctive renewal cause: " + c.field }

// The cohort must name the cause a LeaseLostError's own text omits. Before the
// lease-loss diagnostic existed the returned message carried only
// "lease lost: renewal_unavailable (...)" and the wrapped cause was lost.
func TestWorkerHardeningResultLeaseLossDiagnostic(t *testing.T) {
	cause := &hardeningLeaseLossCause{field: "renewal-transport-refusal"}
	lost := &executor.LeaseLostError{
		Loss: executor.LeaseLoss{
			ExecutionID: "execution-correlation",
			TaskID:      "task-correlation",
			Reason:      executor.LeaseLossRenewalUnavailable,
			ObservedAt:  time.Now().UTC(),
		},
		Err: cause,
	}
	returned := make(chan hardeningResultExit, 1)
	returned <- hardeningResultExit{Worker: 5, Err: fmt.Errorf("workflow fixture claim acknowledgment: %w", lost)}
	got := hardeningResultCohort(t.Context(), map[string]string{"pending": "fixture"}, make(chan string), returned)
	if !errors.Is(got, lost) {
		t.Fatalf("cohort discarded the typed lease loss: %v", got)
	}
	text := got.Error()
	for _, want := range []string{
		"result worker 5 returned before cohort barrier",
		"lease_loss reason=" + string(executor.LeaseLossRenewalUnavailable),
		"cause=" + cause.Error(),
		"cause_type=" + fmt.Sprintf("%T", cause),
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("lease-loss diagnostic dropped %q: %s", want, text)
		}
	}
}

// WorkflowRunner expects a pre-owned work session, as its own owner-backend
// fixtures do. Unlike RunnerRuntime, it does not acknowledge the lease itself.
// Use the real bound event source so the native provider establishes that claim.
func hardeningRunResultBody(ctx context.Context, body *WorkerLoop, lease *executor.TaskLease) error {
	if lease.Workflow != nil {
		if err := body.reporter.AckTask(ctx, lease.LeaseToken); err != nil {
			return fmt.Errorf("workflow fixture claim acknowledgment: %w", err)
		}
	}
	return body.runTaskBody(ctx, lease)
}

// Copy the same acquisition-bound worker body used by the private BASE carrier.
// Binding explicitly requests result evidence, as the fix's own runner tests do.
func hardeningResultBody(loop *WorkerLoop, p *leaseWorkspaceProvisioner, deps *runExecutionDeps) *WorkerLoop {
	body := *loop
	body.reporter, body.provisioner, body.leaseWorkspace = deps.source, deps.provisioner, p
	body.checkpointStore = deps.checkpoints
	body.engineFactory = guardRunEngineFactory(loop.engineFactory, p.handle, deps.session)
	// The fix's flat test invokes a pre-readiness callback with no gate names.
	// Keep that private callback under authority fencing; the event admission
	// wrapper intentionally skips empty gate lists and would omit the injection.
	body.gateRunner = guardedGates{loop.gateRunner, p.handle}
	workflow := *loop.workflowRunner
	workflow.managedWorkspace = true
	workflow.checkpointStore = deps.checkpoints
	workflow.reporter, workflow.provisioner = deps.source, deps.provisioner
	workflow.engineFactory = body.engineFactory
	workflow.gateRunner = newGuardedRunGates(loop.gateRunner, p.handle, deps.session)
	body.workflowRunner = &workflow
	return &body
}

// The real provider requires an owned work session at workflow entry. The
// original fix's backend accepts every entry, so make that precondition explicit
// in the local carrier check instead of hiding a missing bootstrap operation.
type hardeningResultOwnedBackend struct {
	*trustBackend
	token string
	acks  int
}

func (b *hardeningResultOwnedBackend) AckTask(_ context.Context, token string) error {
	b.token = token
	b.acks++
	return nil
}
func (b *hardeningResultOwnedBackend) EnterWorkflowState(ctx context.Context, token, from, state string) error {
	if b.acks != 1 || b.token != token {
		return errors.New("workflow entered before claim acknowledgment")
	}
	return b.trustBackend.EnterWorkflowState(ctx, token, from, state)
}

// This local check exercises the companion's fence and delegating spy through
// both real runners, using the fix's deterministic authority clock. Native
// multi-worker and assembled evidence belong exclusively to the active carrier.
func TestWorkerHardeningResultFence(t *testing.T) {
	for _, workflow := range []bool{true, false} {
		name := "Flat"
		if workflow {
			name = "Workflow"
		}
		t.Run(name, func(t *testing.T) {
			f := newTrustWorkspace(t, true)
			f.lease.Workflow.ProcessYAML += "gate_bindings:\n - transition: {from: working, to: delivered}\n   gate: verification\ngates:\n verification: {}\n"
			if !workflow {
				f.lease.Workflow = nil
			}
			h, c, clock := resultAuthority(t, f)
			s := &hardeningResultState{t: t, target: true, nonce: &hardeningResultNonce{}, initial: make(chan struct{}), failed: make(chan struct{}), frontier: make(chan struct{}), release: make(chan struct{})}
			recording := workspacerecordfake.New(f.provider, s.hooks)
			scoped, p := scopeRunWorkspace(recording, h)
			s.scoped = p
			defer func() {
				select {
				case <-s.release:
				default:
					close(s.release)
				}
				_ = p.closeObservation()
			}() // Cleanup; runner return is checked below.
			wrapped := executor.PreserveWorkspaceResultReconciler(scoped, hardeningResultSpy{s, scoped.(executor.WorkspaceResultReconciler)})
			backend := &hardeningResultOwnedBackend{trustBackend: &trustBackend{}}
			deps, err := bindRunReporting(RunOnceConfig{Reporter: backend}, h, wrapped, 1, "workspace_result")
			if err != nil {
				t.Fatal(err)
			}
			gates := resultReconcileGates{run: func() {
				s.mu.Lock()
				s.fence = true
				s.mu.Unlock()
				clock.advance(time.Second)
				if err := c.renew(false, false); err != nil {
					t.Error(err)
				}
				hardeningCoreAwait(t, s.failed)
			}}
			engine := &trustEngine{run: func(*executor.Workspace) { hardeningCoreAwait(t, s.initial) }}
			outcome := make(chan error, 1)
			ctx := executor.WithRunEventSession(h.Context(), deps.session)
			factory := func(string) (executor.RuntimeEngine, error) { return engine, nil }
			loop := NewWorkerLoop(nil, backend, nil, factory, recording, gates, WorkerIdentity{}, 1, time.Millisecond, time.Millisecond)
			body := hardeningResultBody(loop, p, deps)
			go func() { outcome <- hardeningRunResultBody(ctx, body, f.lease) }()
			select {
			case <-s.frontier:
			case err := <-outcome:
				t.Fatalf("runner omitted repair frontier: %v", err)
			case <-time.After(30 * time.Second):
				t.Fatal("hang watchdog: local frontier missing")
			}
			if !executor.WorktreeRecordActivityStale(s.ws.RootDir) {
				t.Fatal("frontier did not retain stale marker")
			}
			close(s.release)
			if err := hardeningCoreAwait(t, outcome); err != nil {
				t.Fatal(err)
			}
			if backend.acks != 1 || !s.joined || !s.frontierAfter || s.ordinarySuccess != 0 || len(backend.results) != 1 || backend.results[0].WorkspaceResultRef == nil || len(backend.reasons) != 0 {
				t.Fatal("local runner bypassed frontier repair")
			}
		})
	}
}

// The checkpoint decorator follows the fix's post-confirmation deletion seam.
// Its underlying store is the same private checkpoint fake used by runner tests.
type hardeningOutcomeCase struct {
	before                                               bool
	start                                                time.Time
	checkpoints                                          *cpMockCheckpointStore
	atDelete                                             chan *executor.TerminalOutcomeLatch
	deleteRelease, gateReady, gateRelease, lossConfirmed chan struct{}
	confirms                                             sync.Once
	observers, lossReports, lossAccepted                 atomic.Int32
	permits                                              [8]atomic.Int32
	ordersMu                                             sync.Mutex
	orders                                               []string
}

func hardeningClosePhase(ch chan struct{}) {
	select {
	case <-ch:
	default:
		close(ch)
	}
}
func newHardeningOutcomeCase(t *testing.T, before bool) *hardeningOutcomeCase {
	c := &hardeningOutcomeCase{before: before, start: time.Now(), checkpoints: newCPMockCheckpointStore(), atDelete: make(chan *executor.TerminalOutcomeLatch, 1), deleteRelease: make(chan struct{}), gateReady: make(chan struct{}, 1), gateRelease: make(chan struct{}), lossConfirmed: make(chan struct{})}
	t.Cleanup(func() { hardeningClosePhase(c.deleteRelease); hardeningClosePhase(c.gateRelease) })
	return c
}
func (c *hardeningOutcomeCase) observe(phase string) {
	c.observers.Add(1)
	if phase == "confirmed" {
		c.confirms.Do(func() { close(c.lossConfirmed) })
	}
}

// hardeningOrderElapsedMillis is the one monotonic origin every outcome-ordering
// diagnostic shares, so a peer loss and the target's barrier milestones compare
// even when they arrive from different goroutines.
func (c *hardeningOutcomeCase) hardeningOrderElapsedMillis() int64 {
	return time.Since(c.start).Milliseconds()
}

// markOrder records one target-side ordering milestone. It only feeds failure
// output; a passing run never renders the timeline.
func (c *hardeningOutcomeCase) markOrder(name string) {
	c.ordersMu.Lock()
	c.orders = append(c.orders, fmt.Sprintf("%s@%dms", name, c.hardeningOrderElapsedMillis()))
	c.ordersMu.Unlock()
}

// orderTimeline renders the milestones as indented continuation lines, so the
// parent capstone's assertion-line filter keeps them beneath the fatal line.
func (c *hardeningOutcomeCase) orderTimeline() string {
	c.ordersMu.Lock()
	defer c.ordersMu.Unlock()
	lines := make([]string, 0, len(c.orders))
	for _, order := range c.orders {
		lines = append(lines, "    ordering "+order)
	}
	return strings.Join(lines, "\n")
}

// peerLossDiagnostic renders a peer's authority loss with the peer index, loss
// reason, observer phase, the loss's observed time and the shared elapsed
// clock. LeaseLoss.Lease is a bearer value; only the public LeaseID fingerprint
// is printed.
func (c *hardeningOutcomeCase) peerLossDiagnostic(peer int, loss executor.LeaseLoss, phase string) string {
	observed := "unset"
	if !loss.ObservedAt.IsZero() {
		observed = loss.ObservedAt.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("peer %d lost authority during outcome ordering: reason=%s phase=%s lease_id=%s observed_at=%s elapsed_ms=%d", peer, loss.Reason, phase, LeaseID(loss.Lease), observed, c.hardeningOrderElapsedMillis())
}
func (c *hardeningOutcomeCase) parkGate(t *testing.T, ctx context.Context) {
	// Native process evidence is frozen only after the engine has actually joined.
	// This keeps the inverse control's permit under the real holding-provider policy.
	if d := executor.ProcessDrainEvidenceFromContext(ctx); d.State != "proven_drained" {
		t.Error("preconfirmation gate lacks actual engine drain proof")
	}
	c.gateReady <- struct{}{}
	select {
	case <-c.gateRelease:
	case <-ctx.Done():
	}
}

type hardeningOutcomeCheckpoints struct {
	executor.CheckpointStore
	ordering *hardeningOutcomeCase
}

func (s hardeningOutcomeCheckpoints) DeleteCheckpoint(ctx context.Context, id string) error {
	owner := executor.TerminalOutcomeLatchFromContext(ctx)
	s.ordering.atDelete <- owner
	select {
	case <-s.ordering.deleteRelease:
	case <-ctx.Done():
		return ctx.Err()
	}
	return s.CheckpointStore.DeleteCheckpoint(ctx, id)
}

type hardeningOutcomeCertificate struct {
	TaskID                                string
	Ref                                   *executor.WorkspaceResultRef
	Engines, Completes, Failures, Permits int
}
type hardeningOutcomeLedger struct {
	Arm, Target                                                                string
	Before                                                                     bool
	Confirmed                                                                  bool
	LossProofConfirmed                                                         bool
	LossDrain                                                                  *executor.DrainEvidence
	Transitions, DiagnosticsBefore, DiagnosticsAfter                           uint64
	Lost                                                                       bool
	Observers, LossReports, LossAccepted, PermitsBefore, PermitsAfter, Deletes int
	Certificates                                                               []hardeningOutcomeCertificate
}

// hardeningCauseChain renders every error reachable from err — through both the
// single-wrap errors.Unwrap chain and the multi-error Unwrap() []error contract
// — so a failure message names the cause a wrapper's Error() would otherwise
// print only as its summary. Every line after the first is indented, matching
// testing's own decoration, so the parent's assertion-line filter retains it as
// a continuation instead of discarding the C and D causes.
func hardeningCauseChain(err error) string {
	if err == nil {
		return "<nil>"
	}
	const maxDepth = 12
	var lines []string
	var walk func(error, int)
	walk = func(current error, depth int) {
		if current == nil {
			return
		}
		lines = append(lines, strings.Repeat("    ", depth)+current.Error())
		if depth >= maxDepth {
			lines = append(lines, "    [cause chain truncated]")
			return
		}
		if joined, ok := current.(interface{ Unwrap() []error }); ok {
			for _, child := range joined.Unwrap() {
				walk(child, depth+1)
			}
			return
		}
		walk(errors.Unwrap(current), depth+1)
	}
	walk(err, 0)
	return strings.Join(lines, "\n")
}

// hardeningLeaseLossDiagnostic renders the facts a LeaseLostError's own text
// omits: the loss reason and observation time, the wrapped cause with its
// dynamic type, and whether the body context was cancelled with an error or a
// cause. It returns "" when the chain carries no typed lease loss.
func hardeningLeaseLossDiagnostic(err, bodyErr, bodyCause error) string {
	var lost *executor.LeaseLostError
	if !errors.As(err, &lost) || lost == nil {
		return ""
	}
	cause, causeType := "no cause recorded", "<nil>"
	if lost.Err != nil {
		cause, causeType = lost.Err.Error(), fmt.Sprintf("%T", lost.Err)
	}
	observed := "unset"
	if !lost.Loss.ObservedAt.IsZero() {
		observed = lost.Loss.ObservedAt.UTC().Format(time.RFC3339Nano)
	}
	contextErr, contextCause := "unset", "unset"
	if bodyErr != nil {
		contextErr = bodyErr.Error()
	}
	if bodyCause != nil {
		contextCause = bodyCause.Error()
	}
	return fmt.Sprintf("lease_loss reason=%s observed_at=%s cause=%s cause_type=%s context_error=%s context_cause=%s", lost.Loss.Reason, observed, cause, causeType, contextErr, contextCause)
}

// hardeningRenewalDiagnostic reports the renewal activity the fixture observed
// locally for one worker: how many renewals its controller accepted (the
// observer's epoch, falling back to the client's acknowledged RPCs) and how
// long ago the last client acknowledgment landed. It is empty when the worker
// recorded none, so an exit without observable renewal activity stays unchanged.
func hardeningRenewalDiagnostic(h *LeaseHandle, s *hardeningResultState) string {
	if s == nil {
		return ""
	}
	accepted := uint64(0)
	if acked := s.renewalAccepted.Load(); acked > 0 {
		accepted = uint64(acked)
	}
	last := s.renewalLastNanos.Load()
	if h != nil {
		h.mu.Lock()
		controller := h.renewal
		h.mu.Unlock()
		if controller != nil && controller.observer != nil {
			controller.observer.mu.Lock()
			if recorded := controller.observer.epochs[h.binding.Lease]; recorded != 0 {
				accepted = recorded
			}
			controller.observer.mu.Unlock()
		}
	}
	if accepted == 0 {
		return ""
	}
	if last == 0 {
		return fmt.Sprintf("renewals accepted=%d last_accepted=unset", accepted)
	}
	return fmt.Sprintf("renewals accepted=%d since_last_accepted=%s", accepted, time.Since(time.Unix(0, last)).Round(time.Millisecond))
}

func hardeningRunOutcomeCase(t *testing.T, root, arm string, c *hardeningOutcomeCase, clients []*hardeningClient, loops []*WorkerLoop, handles []*LeaseHandle, leases []*executor.TaskLease, states []*hardeningResultState, releases []chan struct{}, outcomes []chan error, snapshot func() []uint64, waitPeers func([]uint64)) {
	t.Helper()
	h := handles[0]
	var deleteReleasePhase func()
	// Obtain an actual decoded native heartbeat while all engines remain gated.
	// Queue a matching fault candidate at the fix's consumer seam. It models a
	// notification already in flight, not a new revocation of the completed row.
	heartbeat, err := clients[0].Heartbeat(h.Context())
	if err != nil || !heartbeat.OK || len(heartbeat.LostLeases) != 0 {
		t.Fatal("native heartbeat carrier was not healthy", err)
	}
	candidate := executor.LeaseLoss{ExecutionID: h.binding.ExecutionID, TaskID: h.binding.TaskID, Lease: h.binding.Lease, Reason: executor.LeaseLossExpired}
	heartbeat.LostLeases = append(heartbeat.LostLeases, candidate)
	pending, deliver, consumed := make(chan struct{}), make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { hardeningClosePhase(deliver) })
	go func() { close(pending); <-deliver; loops[0].consumeHeartbeat(heartbeat, nil); close(consumed) }()
	hardeningCoreAwait(t, pending)
	close(releases[0])
	var baseline executor.TerminalOutcomeSnapshot
	if c.before {
		select {
		case <-c.gateReady:
			c.markOrder("gate_barrier")
		case err := <-outcomes[0]:
			t.Fatalf("target returned before preconfirmation gate: %s", hardeningCauseChain(err))
		case <-time.After(30 * time.Second):
			t.Fatal("hang watchdog: preconfirmation gate missing")
		}
		baseline = h.outcome.Snapshot()
		if baseline.Confirmed || baseline.Accepted || baseline.Loss != nil || baseline.ConfirmationTransitions != 0 || h.Check() != nil {
			t.Fatal("preconfirmation ordering did not retain live authority")
		}
	} else {
		var owner *executor.TerminalOutcomeLatch
		select {
		case owner = <-c.atDelete:
			c.markOrder("checkpoint_barrier")
			deleteReleasePhase = hardeningCorePhase(t, "at-delete-to-delete-release")
		case err := <-outcomes[0]:
			t.Fatalf("target returned before confirmed checkpoint barrier: %s", hardeningCauseChain(err))
		case <-time.After(30 * time.Second):
			t.Fatal("hang watchdog: confirmed checkpoint barrier missing")
		}
		if owner != h.outcome {
			t.Fatal("checkpoint barrier observed an unrelated outcome owner")
		}
		baseline = owner.Snapshot()
		if !baseline.Confirmed || !baseline.Accepted || baseline.ConfirmationTransitions != 1 || baseline.Loss != nil || !h.CanCleanup() {
			t.Fatal("checkpoint barrier did not observe one confirmed outcome")
		}
	}
	// The handle must remain in the real worker roster throughout delivery.
	roster := loops[0].snapshotHandles()
	if len(roster) != 1 || roster[0] != h || c.permits[0].Load() != 0 || c.observers.Load() != 0 || c.lossReports.Load() != 0 {
		t.Fatal("outcome ordering lost pending acquisition ownership")
	}
	c.markOrder("wait_peers_start")
	waitPeers(snapshot())
	c.markOrder("wait_peers_return")
	close(deliver)
	c.markOrder("deliver_closed")
	hardeningCoreAwait(t, consumed) // Joins the actual lifecycle consumer, not a receipt-before-write proxy.
	c.markOrder("heartbeat_consumed")
	after := h.outcome.Snapshot()
	if c.before {
		if after.Confirmed || after.ConfirmationTransitions != 0 || after.Loss == nil || !errors.Is(h.LossError(), executor.ErrLeaseLost) || h.CanCleanup() {
			t.Fatal("preconfirmation heartbeat loss failed to revoke authority")
		}
		hardeningCoreAwait(t, h.observed)
		hardeningCoreAwait(t, c.lossConfirmed)
		h.mu.Lock()
		proofConfirmed := h.lossProofConfirmed
		h.mu.Unlock()
		frozen := h.outcome.LossProcessDrain()
		if !proofConfirmed || frozen == nil || frozen.State != "proven_drained" || c.permits[0].Load() != 1 {
			t.Fatal("preconfirmation loss permit did not release through confirmProcessLoss")
		}
		loops[0].runs.cleanup.Wait()
		if c.lossAccepted.Load() != 1 || c.lossReports.Load() < 1 || c.observers.Load() < 2 || c.permits[0].Load() != 1 {
			t.Fatal("preconfirmation loss did not publish and release exactly once")
		}
		hardeningClosePhase(c.gateRelease)
		c.markOrder("gate_released")
	} else {
		// This assertion precedes cleanup release, retirement and all teardown. The
		// confirmed-guard mutant cannot be hidden by a retired handle's rejection.
		if !after.Confirmed || after.Loss != nil || after.ConfirmationTransitions != 1 || after.Diagnostics != baseline.Diagnostics+1 || h.LossError() != nil || context.Cause(h.Context()) != nil || !h.CanCleanup() || c.observers.Load() != 0 || c.lossReports.Load() != 0 || c.permits[0].Load() != 0 {
			t.Fatal("confirmed outcome overwritten by late heartbeat loss")
		}
		if deleteReleasePhase != nil {
			deleteReleasePhase()
		}
		hardeningClosePhase(c.deleteRelease)
		c.markOrder("delete_released")
	}
	result := hardeningCoreAwait(t, outcomes[0])
	c.markOrder("target_outcome")
	resolved := executor.ResolveRunOutcome(h.Context(), result)
	if c.before {
		if !errors.Is(resolved, executor.ErrLeaseLost) {
			t.Fatalf("preconfirmation result lost its authority-loss outcome: %s\n%s", hardeningCauseChain(resolved), c.orderTimeline())
		}
	} else if resolved != nil || result != nil {
		t.Fatalf("confirmed completion returned a late-loss outcome: resolved=%s result=%s\n%s", hardeningCauseChain(resolved), hardeningCauseChain(result), c.orderTimeline())
	}
	permitsBefore := int(c.permits[0].Load())
	loops[0].retireExecution(h)
	loops[0].retireExecution(h) // Retirement is idempotent, including its permit callback.
	if c.permits[0].Load() != 1 {
		t.Fatal("outcome ordering released the target permit more than once")
	}
	for i := 1; i < 8; i++ {
		close(releases[i])
	}
	for i := 1; i < 8; i++ {
		if err := hardeningCoreAwait(t, outcomes[i]); err != nil {
			t.Fatalf("outcome peer failed: %s", hardeningCauseChain(err))
		}
		loops[i].retireExecution(handles[i])
		if c.permits[i].Load() != 1 {
			t.Fatal("outcome peer permit was not released once")
		}
	}
	c.checkpoints.mu.Lock()
	deletes := c.checkpoints.deleteCount
	c.checkpoints.mu.Unlock()
	target := states[0]
	target.mu.Lock()
	if c.before {
		if target.completes != 0 || target.failures != 0 || target.result != nil || deletes != 0 {
			t.Error("preconfirmation loss admitted a terminal report or checkpoint deletion")
		}
	} else if target.completes != 1 || target.failures != 0 || target.result == nil || deletes != 1 {
		t.Error("confirmed outcome changed its report or cleanup count")
	}
	target.mu.Unlock()
	final := h.outcome.Snapshot()
	acceptedLosses := int32(0)
	if c.before {
		acceptedLosses = 1
	}
	if final.Confirmed != after.Confirmed || final.ConfirmationTransitions != after.ConfirmationTransitions || final.Diagnostics != after.Diagnostics || (final.Loss != nil) != (after.Loss != nil) || c.lossAccepted.Load() != acceptedLosses {
		t.Error("joined outcome or loss diagnostics changed after retirement")
	}

	ledger := hardeningOutcomeLedger{Arm: arm, Target: leases[0].TaskID, Before: c.before, Confirmed: final.Confirmed, Transitions: final.ConfirmationTransitions, DiagnosticsBefore: baseline.Diagnostics, DiagnosticsAfter: after.Diagnostics, Lost: final.Loss != nil, Observers: int(c.observers.Load()), LossReports: int(c.lossReports.Load()), LossAccepted: int(c.lossAccepted.Load()), PermitsBefore: permitsBefore, PermitsAfter: int(c.permits[0].Load()), Deletes: deletes}
	h.mu.Lock()
	ledger.LossProofConfirmed = h.lossProofConfirmed
	h.mu.Unlock()
	ledger.LossDrain = h.outcome.LossProcessDrain()
	for i, s := range states {
		s.mu.Lock()
		if s.engines != 1 || s.failures != 0 || i > 0 && (s.completes != 1 || s.result == nil || !s.joined) {
			t.Error("outcome cohort repeated an engine or terminal report")
		}
		ledger.Certificates = append(ledger.Certificates, hardeningOutcomeCertificate{leases[i].TaskID, s.result, s.engines, s.completes, s.failures, int(c.permits[i].Load())})
		s.mu.Unlock()
	}
	raw, err := json.Marshal(ledger)
	if err != nil {
		t.Fatal(err)
	}
	if err := hardeningWriteFile(filepath.Join(root, "outcome-ledger.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	t.Logf("arm=%s evidence=Composed workers=8 confirmed=%v transitions=%d diagnostics=%d->%d loss_reports=%d loss_accepted=%d permit_before=%d permit_after=%d", arm, ledger.Confirmed, ledger.Transitions, ledger.DiagnosticsBefore, ledger.DiagnosticsAfter, ledger.LossReports, ledger.LossAccepted, ledger.PermitsBefore, ledger.PermitsAfter)
}

// Ordinary package evidence for the same captured-owner/consumer interleaving.
// The active carrier supplies eight native-backed workers and assembled evidence.
func TestWorkerHardeningOutcomeOrdering(t *testing.T) {
	for _, before := range []bool{false, true} {
		name := "after"
		if before {
			name = "before"
		}
		t.Run(name, func(t *testing.T) {
			f, _ := workflowFinalizerCase(t, "complete")
			loop := f.loop(true, nil)
			var published, released atomic.Int32
			loop.SetLeaseLossObserver(func(executor.LeaseLoss, string) { published.Add(1) })
			lease, h, err := loop.captureExecution(t.Context(), f.lease, func() { released.Add(1) })
			if err != nil {
				t.Fatal(err)
			}
			defer loop.retireExecution(h)
			_ = admitFinalizerLossRenewal(t, loop, h, lease.LeaseTimeout)
			reply := HeartbeatResponse{OK: true, LostLeases: []executor.LeaseLoss{{ExecutionID: h.binding.ExecutionID, TaskID: h.binding.TaskID, Lease: h.binding.Lease, Reason: executor.LeaseLossExpired}}}
			inject := func() { loop.consumeHeartbeat(reply, nil) }
			if before {
				inject()
			} else {
				loop.SetCheckpointStore(finalizerLossCheckpointStore{CheckpointStore: f.store, beforeDelete: func() {
					snapshot := h.outcome.Snapshot()
					if !snapshot.Confirmed || snapshot.ConfirmationTransitions != 1 || snapshot.Loss != nil {
						t.Error("local checkpoint was not confirmed before candidate")
					}
					inject()
					after := h.outcome.Snapshot()
					if after.Loss != nil || after.Diagnostics != snapshot.Diagnostics+1 || released.Load() != 0 || published.Load() != 0 {
						t.Error("confirmed outcome overwritten by late heartbeat loss")
					}
				}})
			}
			result := loop.executionLoop(h).runTaskBody(h.Context(), lease)
			resolved := executor.ResolveRunOutcome(h.Context(), result)
			if before {
				hardeningCoreAwait(t, h.observed)
				loop.runs.cleanup.Wait()
				if !errors.Is(resolved, executor.ErrLeaseLost) || h.outcome.Confirmed() || released.Load() != 1 || published.Load() == 0 {
					t.Fatal("local early loss did not revoke authority")
				}
				f.trace.wantReports(t)
			} else {
				if resolved != nil || h.LossError() != nil || !h.outcome.Confirmed() || h.outcome.Snapshot().ConfirmationTransitions != 1 {
					t.Fatal("local confirmed outcome did not survive candidate", resolved)
				}
				f.trace.wantReports(t, "complete")
			}
			loop.retireExecution(h)
			if released.Load() != 1 {
				t.Fatal("local outcome released permit more than once")
			}
		})
	}
}

// The peer-loss observer is only reachable in the active capstone carrier, so
// exercise the smallest seam that renders its failure text and prove the
// capstone's filter keeps it. Before this change the legacy observer text
// carried no peer index, reason, phase or elapsed clock.
func TestWorkerHardeningPeerLossDiagnostic(t *testing.T) {
	start := time.Now().Add(-2500 * time.Millisecond)
	c := &hardeningOutcomeCase{start: start}
	loss := executor.LeaseLoss{
		ExecutionID: "execution-correlation",
		TaskID:      "task-correlation",
		Lease:       executor.LeaseRef{Token: "bearer-token-secret", Generation: "generation-secret"},
		Reason:      executor.LeaseLossRenewalUnavailable,
		ObservedAt:  start.Add(1200 * time.Millisecond).UTC(),
	}
	got := c.peerLossDiagnostic(3, loss, "cleanup_pending")
	for _, want := range []string{
		"peer 3 lost authority during outcome ordering",
		"reason=" + string(loss.Reason),
		"phase=cleanup_pending",
		"observed_at=" + loss.ObservedAt.Format(time.RFC3339Nano),
		"lease_id=" + LeaseID(loss.Lease),
	} {
		if !strings.Contains(got, want) {
			t.Errorf("peer loss diagnostic dropped %q: %s", want, got)
		}
	}
	for _, forbidden := range []string{loss.Lease.Token, loss.Lease.Generation, loss.ExecutionID, loss.TaskID} {
		if strings.Contains(got, forbidden) {
			t.Errorf("peer loss diagnostic leaked bearer or correlation value %q: %s", forbidden, got)
		}
	}
	if at := strings.Index(got, "elapsed_ms="); at < 0 {
		t.Errorf("peer loss diagnostic dropped the elapsed clock: %s", got)
	} else {
		var elapsed int64
		if _, err := fmt.Sscanf(got[at:], "elapsed_ms=%d", &elapsed); err != nil || elapsed < 2000 {
			t.Errorf("peer loss diagnostic did not measure elapsed from the shared scenario start: %s", got)
		}
	}
	unset := c.peerLossDiagnostic(5, executor.LeaseLoss{Reason: executor.LeaseLossExpired}, "cleanup_pending")
	if !strings.Contains(unset, "peer 5") || !strings.Contains(unset, "observed_at=unset") {
		t.Errorf("unset observation diagnostic incomplete: %s", unset)
	}
	// Barrier milestones share the same clock and ride as indented continuation
	// lines that the capstone filter keeps beneath the fatal line.
	c.markOrder("checkpoint_barrier")
	c.markOrder("target_outcome")
	timeline := c.orderTimeline()
	for _, want := range []string{"ordering checkpoint_barrier@", "ordering target_outcome@"} {
		if !strings.Contains(timeline, want) {
			t.Errorf("ordering timeline dropped %q: %s", want, timeline)
		}
	}
	for _, line := range strings.Split(timeline, "\n") {
		if line != "" && line[0] != ' ' {
			t.Errorf("ordering timeline line is not indented for the filter: %q", line)
		}
	}
}
