//go:build darwin || linux

package runcomposition_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/cli"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

// External owner-package tests can compose both host packages without creating
// a production import cycle. The backend itself retains every optional port.
func startNativeBackend(t *testing.T, trace *startTransport) (worker.TaskLeaser, executor.TaskSource, worker.WorkerLifecycle, *plugin.ComponentRouter) {
	t.Helper()
	private := t.TempDir()
	wrapper, status := filepath.Join(private, "provider"), filepath.Join(private, "exit")
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }
	script := fmt.Sprintf("#!/bin/sh\numask 077\n%s -test.run='^TestWorkerHardeningNativeProviderFixture$' -test.count=1\nrc=$?\nprintf '%%s\\n' \"$rc\" > %s\nexit \"$rc\"\n", quote(os.Getenv("GO_WORKER_HARDENING_PROVIDER")), quote(status))
	if err := startWrite(wrapper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	tr := plugin.NewStdioTransport(wrapper)
	for _, key := range []string{"HOME", "WEFT_HOME", "WEFT_RUNTIME_DIR", "WEFT_BUNDLED_PLUGIN_CACHE", "WEFT_PROJECT_ROOT", "GO_WEFT_TEST_ISOLATED"} {
		tr.SetEnv(key, os.Getenv(key))
	}
	tr.SetEnv("GO_WORKER_HARDENING_PROVIDER_ACTIVE", "1")
	tr.SetEnv("WEFT_WORKER_CREDENTIAL", "")
	if err := tr.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := tr.Close(); err != nil {
			t.Error("native provider close", err)
		}
		data, err := startRead(status)
		if err != nil || strings.TrimSpace(string(data)) != "0" || strings.Contains(string(tr.Stderr()), "DATA RACE") {
			t.Error("native provider own exit or race receipt failed", err, string(data))
		}
	})
	if _, err := plugin.ExchangeHandshake(tr, slog.Default(), 30*time.Second); err != nil {
		t.Fatal(err)
	}
	tr.StartReadLoop()
	data, err := startRead(os.Getenv("GO_WORKER_HARDENING_MANIFEST"))
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := plugin.ParseManifest(data)
	if err != nil {
		t.Fatal(err)
	}
	trace.StdioTransport = tr
	manager := plugin.NewPluginManager()
	manager.InsertTestPlugin(manifest.Name, &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: manifest, Source: plugin.SourceProject}, State: plugin.StateActive, ActiveComps: map[string]bool{"daemon": true}, Transport: trace})
	t.Cleanup(func() { _ = manager.Close() }) // Transport own exit is checked separately above.
	router := plugin.NewComponentRouter(manager)
	leaser, source, lifecycle := cli.NewPluginWorkerBackend(router)
	return leaser, source, lifecycle, router
}

func startRead(path string) ([]byte, error) {
	path = filepath.Clean(path)
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }() // Preserve the content error.
	return root.ReadFile(filepath.Base(path))
}

func startWrite(path string, data []byte, mode os.FileMode) error {
	path = filepath.Clean(path)
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }() // Preserve the write error.
	return root.WriteFile(filepath.Base(path), data, mode)
}

func startJSON(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := startWrite(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

const (
	startBarrierBudget = 90 * time.Second
	startAttemptBudget = time.Minute
)

func startWait[T any](t *testing.T, ctx context.Context, ch <-chan T, label string) T {
	t.Helper()
	watchdog := time.NewTimer(startBarrierBudget)
	defer watchdog.Stop() // Hang reporting only; channel receipts order every frontier.
	select {
	case value := <-ch:
		return value
	case <-ctx.Done():
		t.Fatal("start companion cancelled waiting for "+label, ctx.Err())
	case <-watchdog.C:
		t.Fatal("start companion missing barrier: " + label)
	}
	var zero T
	return zero
}

func newStartCohort(t *testing.T) *startCohort {
	s := &startCohort{
		t: t, certs: make(map[string]*startCertificate), ready: make(chan struct{}),
		entered: make(chan int, 8), renewals: make(chan int, 1024),
		settled: make(chan int, 16), permits: make(chan int, 8),
		launch: make(chan struct{}), peers: make(chan struct{}), failed: make(chan startPeerFailure, 8), ctx: t.Context(), clock: time.Now(),
	}
	for i := 1; i < len(s.admit); i++ {
		s.admit[i] = make(chan struct{})
	}
	s.admit[0] = s.launch
	return s
}

func awaitStartReceipt[T any](ctx context.Context, s *startCohort, ch <-chan T, budget time.Duration) (T, error) {
	watchdog := time.NewTimer(budget)
	defer watchdog.Stop()
	var zero T
	select {
	case failure := <-s.failed:
		return zero, failure
	case value := <-ch:
		if err := s.firstFailure(); err != nil {
			return zero, err
		}
		return value, nil
	case <-ctx.Done():
		return zero, ctx.Err()
	case <-watchdog.C:
		if err := s.firstFailure(); err != nil {
			return zero, err
		}
		return zero, context.DeadlineExceeded
	}
}

func startAwait[T any](t *testing.T, ctx context.Context, s *startCohort, ch <-chan T, label string) T {
	t.Helper()
	value, err := awaitStartReceipt(ctx, s, ch, startBarrierBudget)
	if err != nil {
		t.Fatalf("start companion waiting for %s: %v", label, err)
	}
	return value
}

func (o startObserver) Started(ctx context.Context, identity execproc.ProcessIdentity) error {
	if o.trace.worker != 0 {
		observed := time.Now()
		o.trace.startOnce.Do(func() { o.trace.started <- observed })
	}
	err := o.ProcessObserver.Started(ctx, identity)
	if err != nil {
		o.trace.fail(public.MethodWorkerProcessRecord, "running: "+err.Error())
	}
	return err
}

// startPeerFailure owns a printable diagnostic, never the bearer grant or wire payload.
type startPeerFailure struct {
	worker               int
	task, method, reason string
}

func (f startPeerFailure) Error() string {
	return fmt.Sprintf("peer %d task=%s method=%s: %s", f.worker, f.task, f.method, f.reason)
}

func (s *startCohort) recordFailureLocked(failure startPeerFailure) {
	if s.ctx.Err() != nil || s.failedWorkers[failure.worker] {
		return
	}
	s.failedWorkers[failure.worker] = true
	if s.failure == nil {
		s.failure = &failure
	}
	s.failed <- failure // One event per worker, including when the coordinator is elsewhere.
}

func (s *startCohort) firstFailure() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure != nil {
		return *s.failure
	}
	return nil
}

func (tr *startTransport) fail(method, reason string) {
	s := tr.cohort
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recordFailureLocked(startPeerFailure{tr.worker, tr.grant.TaskID, method, reason})
}

func (tr *startTransport) observeOutcome(ctx context.Context, req *plugin.Request, response *plugin.Response, err error) {
	if response == nil && err == nil {
		err = errors.New("native response missing")
	} else if response != nil && response.Error != nil {
		err = response.Error
	}
	var wire *plugin.ProtocolError
	if errors.As(err, &wire) && wire != nil && wire.Code == "INTERNAL" {
		tr.cohort.t.Error("start store error escaped as INTERNAL")
	}

	switch req.Method {
	case hostproto.MethodWorkerRegister:
		if err != nil {
			tr.fail(req.Method, err.Error())
		}
	case public.MethodWorkerRenew, public.MethodWorkerLeaseLost, public.MethodWorkerDecline,
		public.MethodWorkerFail, public.MethodWorkerEscalate, public.MethodWorkerComplete,
		public.MethodWorkerReleaseHold:
		tr.observeBoundOutcome(ctx, req, err)
	}
}

func (tr *startTransport) observeBoundOutcome(ctx context.Context, req *plugin.Request, err error) {
	s := tr.cohort
	binding, bound := executor.LeaseBindingFromContext(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if req.Method != public.MethodWorkerReleaseHold && (!bound ||
		tr.grant.TaskID != binding.TaskID || tr.grant.Lease != binding.Lease ||
		tr.grant.ExecutionID != "" && tr.grant.ExecutionID != binding.ExecutionID) {
		s.recordFailureLocked(startPeerFailure{tr.worker, tr.grant.TaskID, req.Method, "response lost the fixture grant binding"})
		return
	}
	var reason string
	switch req.Method {
	case public.MethodWorkerRenew:
		if !tr.renewed {
			tr.renewed = true
			tr.bootstrapError = public.DecodeRenewalError(ctx, err)
		}
		return // A rolling transient alone does not settle the acquisition.
	case public.MethodWorkerLeaseLost:
		var params public.WorkerLeaseLostParams
		if json.Unmarshal(req.Params, &params) == nil && params.Loss.TaskID == binding.TaskID &&
			params.Loss.Lease == binding.Lease && params.Loss.ExecutionID == binding.ExecutionID {
			reason = string(params.Loss.Reason)
		} else {
			reason = "invalid loss binding"
		}
	case public.MethodWorkerFail:
		var params public.WorkerFailParams
		if decodeErr := json.Unmarshal(req.Params, &params); decodeErr != nil {
			reason = "invalid failure report"
		} else if tr.worker == 0 && err == nil && !strings.HasPrefix(params.Reason, executor.ExecutionTimeoutReason) {
			return // The target's three ordinary Fails are certified separately.
		} else {
			reason = params.Reason
		}
	case public.MethodWorkerComplete:
		if tr.worker != 0 && startGateOpen(s.peers) && err == nil {
			return
		}
		reason = "unexpected or premature completion"
	case public.MethodWorkerEscalate:
		var params public.WorkerEscalateParams
		reason = "unexpected escalation"
		if json.Unmarshal(req.Params, &params) == nil && params.Event.Reason != "" {
			reason += ": " + params.Event.Reason
		}
	case public.MethodWorkerDecline:
		reason = "acquisition declined"
	case public.MethodWorkerReleaseHold:
		reason = "unexpected release-hold"
	}
	if err != nil {
		reason = fmt.Sprintf("%s: %v", reason, err)
	}
	if tr.bootstrapError != nil {
		reason = fmt.Sprintf("%s; %s: %v", reason, public.MethodWorkerRenew, tr.bootstrapError)
	}
	s.recordFailureLocked(startPeerFailure{tr.worker, tr.grant.TaskID, req.Method, reason})
}

// This receipt opens fixture admission only if it matches the native grant.
func (tr *startTransport) renewalReceipt(response *plugin.Response) bool {
	var renewal worker.LeaseRenewal
	return json.Unmarshal(response.Result, &renewal) == nil && renewal.Lease == tr.grant.Lease &&
		!renewal.ServerTime.IsZero() && renewal.ExpiresAt.After(renewal.ServerTime)
}

func (s *startCohort) observeRunError(task, method string, cause error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cert := s.certs[task]
	if cert == nil || cert.Grants == 0 {
		return
	}
	var handled *executor.HandledRunError
	if cert.worker == 0 && cert.Fails != 0 && errors.As(cause, &handled) && !errors.Is(cause, executor.ErrExecutionTimeout) {
		return
	}
	reason := fmt.Sprint(cause)
	var loss *executor.LeaseLostError
	if errors.As(cause, &loss) && loss.Err != nil {
		reason = fmt.Sprintf("%s: %v", reason, loss.Err)
	}
	s.recordFailureLocked(startPeerFailure{cert.worker, task, method, reason})
}

func startGateOpen(gate <-chan struct{}) bool {
	select {
	case <-gate:
		return true
	default:
		return false
	}
}

func (tr *startTransport) awaitAdmission(ctx context.Context) (err error) {
	s := tr.cohort
	if tr.worker == 0 {
		s.mu.Lock()
		firstPoll := s.target.waitEntry.IsZero()
		if firstPoll {
			s.target.waitEntry = time.Now()
		}
		s.mu.Unlock()
		if firstPoll {
			defer func() {
				s.mu.Lock()
				defer s.mu.Unlock()
				s.target.waitExit = time.Now()
				s.target.pollError = err
				if err == nil {
					s.target.forwarded = s.target.waitExit
				}
			}()
		}
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.ready:
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.admit[tr.worker]:
		return ctx.Err()
	}
}

func (s *startCohort) openStartGate(t *testing.T, gate chan struct{}) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure != nil {
		t.Fatal(s.failure)
	}
	close(gate)
}

func (s *startCohort) advancePeer(ctx context.Context, peer int, budget time.Duration) error {
	receipt, err := awaitStartReceipt(ctx, s, s.entered, budget)
	if err != nil {
		return fmt.Errorf("waiting for peer %d FIFO %s readiness: %w", peer, s.fifos[peer], err)
	}
	if receipt != peer {
		return fmt.Errorf("waiting for peer %d FIFO readiness: got peer %d", peer, receipt)
	}
	renewed, err := awaitStartReceipt(ctx, s, s.renewals, budget)
	if err != nil {
		return fmt.Errorf("waiting for peer %d post-readiness native renewal: %w", peer, err)
	}
	if renewed != peer {
		return fmt.Errorf("waiting for peer %d post-readiness native renewal: got peer %d", peer, renewed)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure != nil {
		return *s.failure
	}
	if peer+1 < len(s.admit) {
		close(s.admit[peer+1])
	} else {
		s.target.frontier = time.Now()
		close(s.launch)
	}
	return nil
}

type startTargetTiming struct {
	waitEntry, waitExit, frontier, forwarded, firstGrant time.Time
	attemptEntry, checkExit, deadline                    time.Time
	budget                                               time.Duration
	firstTask, attemptTask, outcome                      string
	pollError                                            error
}

func (s *startCohort) checkTargetLaunch(ctx context.Context, lease executor.TaskLease) error {
	entry := time.Now()
	deadline, _ := ctx.Deadline()
	var err error
	switch {
	case ctx.Err() != nil:
		err = ctx.Err()
	case !startGateOpen(s.launch):
		err = errors.New("proven target entered attempt before seven renewing peers")
	}
	exit := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.target.attemptEntry, s.target.checkExit, s.target.deadline = entry, exit, deadline
	s.target.budget = executor.EffectiveExecutionTimeout(lease)
	s.target.attemptTask = lease.TaskID
	if err == nil {
		s.target.outcome = "already_open"
	} else {
		s.target.outcome = err.Error()
	}
	return err
}

func (s *startCohort) logTargetTiming() {
	s.mu.Lock()
	defer s.mu.Unlock()
	millis := func(end, start time.Time) string {
		if end.IsZero() || start.IsZero() {
			return "missing"
		}
		return fmt.Sprint(end.Sub(start).Milliseconds())
	}
	p := s.target
	s.t.Logf("A/Start target pre-grant worker=0 task=%q wait_entry_ms=%s wait_exit_ms=%s peer_frontier_ms=%s first_forward_ms=%s first_grant_ms=%s pre_grant_wait_ms=%s poll_error=%q",
		p.firstTask, millis(p.waitEntry, s.clock), millis(p.waitExit, s.clock), millis(p.frontier, s.clock),
		millis(p.forwarded, s.clock), millis(p.firstGrant, s.clock), millis(p.waitExit, p.waitEntry), fmt.Sprint(p.pollError))
	outcome, budget := p.outcome, p.budget
	if p.attemptEntry.IsZero() {
		outcome, budget = "not_entered", startAttemptBudget
	}
	s.t.Logf("A/Start target attempt worker=0 task=%q attempt_entry_ms=%s launch_check_exit_ms=%s attempt_park_ms=%s attempt_budget_ms=%d deadline_margin_ms=%s outcome=%q",
		p.attemptTask, millis(p.attemptEntry, s.clock), millis(p.checkExit, s.clock), millis(p.checkExit, p.attemptEntry),
		budget.Milliseconds(), millis(p.deadline, p.checkExit), outcome)
}

func startPeerIO(ctx context.Context, started <-chan time.Time, release <-chan struct{}, budget time.Duration,
	read, write func(context.Context, []byte) error, ready, releaseFailed func(error),
) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		var launched time.Time
		select {
		case <-ctx.Done():
			return
		case launched = <-started:
		}
		if ctx.Err() != nil {
			return
		}
		readCtx, cancel := context.WithDeadline(ctx, launched.Add(budget))
		line := make([]byte, len("ready\n"))
		err := read(readCtx, line)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if err == nil && string(line) != "ready\n" {
			err = fmt.Errorf("unexpected readiness receipt %q", line)
		}
		ready(err)
		if err != nil {
			return
		}
		select {
		case <-release:
		case <-ctx.Done():
			return
		}
		if ctx.Err() != nil {
			return
		}
		writeCtx, cancelWrite := context.WithTimeout(ctx, budget)
		err = write(writeCtx, []byte("finish\n"))
		cancelWrite()
		if err != nil && ctx.Err() == nil {
			releaseFailed(err)
		}
	}()
	return done
}
