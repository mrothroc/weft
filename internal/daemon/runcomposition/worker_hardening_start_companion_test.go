//go:build darwin || linux

package runcomposition_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/runfailure"
	"wefthq.dev/weft/core/testutil/fixturephase"
	"wefthq.dev/weft/core/worker"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/plugin"
)

type startCertificate struct {
	TaskID, Mode, Reason                           string
	worker                                         int
	Attempts, Grants, Reports, Fails, Completes    int
	Registered, Finished, TrustedCause, TypedCause bool
}

type startCohort struct {
	t                *testing.T
	mu               sync.Mutex
	certs            map[string]*startCertificate
	registered       int
	phaseEpoch       time.Time
	ready            chan struct{}
	entered          chan int
	renewals         chan int
	settled, permits chan int
	launch, peers    chan struct{}
	totalRenewals    int
	rolling          [8]int
	fifos            [8]string
	failed           chan startPeerFailure
	failure          *startPeerFailure
	failedWorkers    [8]bool
	admit            [8]chan struct{}
	ctx              context.Context
	clock            time.Time
	target           startTargetTiming
}

// Embed the actual stdio transport, retaining its optional interfaces. Observe
// protocol receipts; production backend codecs still decode every operation.
type startTransport struct {
	*plugin.StdioTransport
	cohort         *startCohort
	worker, grants int
	parked         bool
	entered        atomic.Bool
	started        chan time.Time
	startOnce      sync.Once
	registered     bool
	firstBeat      fixturephase.First
	send           func(context.Context, *plugin.Request) (*plugin.Response, error)
	// The grant and bootstrap diagnostic are guarded by the cohort mutex.
	grant          executor.LeaseBinding
	renewed        bool
	bootstrapError error
}

func (tr *startTransport) phaseRegistration(ctx context.Context, response *plugin.Response) error {
	s := tr.cohort
	var out worker.RegisterResponse
	if err := json.Unmarshal(response.Result, &out); err != nil || !out.Accepted {
		s.mu.Lock()
		s.recordFailureLocked(startPeerFailure{worker: tr.worker, method: hostproto.MethodWorkerRegister, reason: fmt.Sprintf("registration receipt refused: %v", err)})
		s.mu.Unlock()
		return nil
	}
	if tr.registered {
		return nil
	}
	s.mu.Lock()
	s.registered++
	if s.registered == len(s.admit) {
		s.phaseEpoch = time.Now()
		close(s.ready)
	}
	s.mu.Unlock()
	select {
	case <-s.ready:
	case <-ctx.Done():
		return ctx.Err()
	}
	target := s.phaseEpoch.Add(fixturephase.Offset(fixturephase.Cadence, tr.worker, len(s.admit)))
	if err := fixturephase.Wait(ctx, target); err != nil {
		return err
	}
	tr.registered = true
	tr.firstBeat.Schedule(target.Add(fixturephase.Cadence))
	return nil
}

func (tr *startTransport) Send(ctx context.Context, req *plugin.Request) (*plugin.Response, error) {
	s := tr.cohort
	if req.Method == public.MethodWorkerLease {
		limit := 1
		if tr.worker == 0 {
			limit = 3
		}
		if tr.grants == 0 {
			if err := tr.awaitAdmission(ctx); err != nil {
				return nil, err
			}
		}
		if tr.grants >= limit {
			if !tr.parked {
				tr.parked = true
				if tr.worker != 0 && !startGateOpen(s.peers) {
					tr.fail("worker_lease", "returned permit before peer release")
				}
				s.permits <- tr.worker // Poll occurs only after the run releases its permit.
			}
			<-ctx.Done()
			return nil, ctx.Err()
		}
	}
	if req.Method == public.MethodWorkerComplete || req.Method == public.MethodWorkerFail {
		binding, bound := executor.LeaseBindingFromContext(ctx)
		s.mu.Lock()
		if cert := s.certs[binding.TaskID]; bound && cert != nil {
			cert.Reports++
		} else {
			s.t.Error("start report lost its complete lease binding")
		}
		s.mu.Unlock()
	}
	send := tr.send
	if send == nil {
		send = tr.StdioTransport.Send
	}
	if req.Method == hostproto.MethodWorkerHeartbeat {
		tr.firstBeat.Observe(s.t.Log, "A/Start", "heartbeat", tr.worker)
	}
	response, err := send(ctx, req)
	tr.observeOutcome(ctx, req, response, err)
	if err != nil || response == nil {
		return response, err
	}
	if response.Error != nil {
		return response, err
	}
	if req.Method == hostproto.MethodWorkerRegister {
		return response, tr.phaseRegistration(ctx, response)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch req.Method {
	case public.MethodWorkerLease:
		var out public.WorkerLeaseResult
		if err := json.Unmarshal(response.Result, &out); err != nil {
			s.t.Error(err)
		} else if out.TaskID != "" {
			cert := s.certs[out.TaskID]
			if cert == nil {
				s.t.Error("start grant outside independently seeded cohort")
			} else {
				cert.Grants++
				cert.worker = tr.worker
				tr.grants++
				tr.grant = executor.LeaseBinding{
					TaskID: out.TaskID, ExecutionID: out.ExecutionID, Run: out.Run,
					Lease: executor.LeaseRef{Token: out.LeaseToken, Generation: out.LeaseGeneration},
				}
				tr.renewed, tr.bootstrapError = false, nil
				if tr.worker == 0 && tr.grants == 1 {
					s.target.firstGrant = time.Now()
					s.target.firstTask = out.TaskID
				}
			}
		}
	case public.MethodWorkerRenew:
		s.totalRenewals++
		if tr.worker != 0 && tr.entered.Load() && tr.renewalReceipt(response) {
			s.rolling[tr.worker]++
			if s.rolling[tr.worker] == 1 {
				s.renewals <- tr.worker
			}
		}
	case public.MethodWorkerComplete, public.MethodWorkerFail:
		var p struct {
			Reason string `json:"reason"`
		}
		binding, bound := executor.LeaseBindingFromContext(ctx)
		if err := json.Unmarshal(req.Params, &p); err != nil || !bound || s.certs[binding.TaskID] == nil {
			s.t.Error("start report has no cohort binding", err)
			break
		}
		cert := s.certs[binding.TaskID]
		if req.Method == public.MethodWorkerFail {
			cert.Fails++
			cert.Reason = p.Reason
		} else {
			cert.Completes++
		}
		s.settled <- tr.worker
	}
	return response, err
}

type startObserver struct {
	execproc.ProcessObserver
	cohort       *startCohort
	task, binary string
	trace        *startTransport
}

func (o startObserver) BeforeStart(ctx context.Context, nonce string) error {
	if err := o.ProcessObserver.BeforeStart(ctx, nonce); err != nil {
		o.trace.fail(public.MethodWorkerProcessRecord, "launch_pending: "+err.Error())
		return err
	}
	// This runs AFTER the real provider's launch_pending receipt and BEFORE
	// cmd.Start. Removing only our warmed executable creates a genuine ENOENT.
	o.cohort.mu.Lock()
	cert := o.cohort.certs[o.task]
	proven := cert.Mode == "proven"
	if proven {
		cert.Registered = true
	}
	o.cohort.mu.Unlock()
	if proven {
		root, err := os.OpenRoot(filepath.Dir(o.binary))
		if err != nil {
			return err
		}
		defer func() { _ = root.Close() }() // Removal result is authoritative.
		return root.Remove(filepath.Base(o.binary))
	}
	return nil
}

func (o startObserver) Finished(ctx context.Context, evidence execproc.ProcessEvidence) error {
	if err := o.ProcessObserver.Finished(ctx, evidence); err != nil {
		o.trace.fail(public.MethodWorkerProcessRecord, "finished: "+err.Error())
		return err
	}
	o.cohort.mu.Lock()
	defer o.cohort.mu.Unlock()
	cert := o.cohort.certs[o.task]
	if cert.Mode == "proven" {
		if !cert.Registered || !evidence.NotStarted || !evidence.DrainKnown || evidence.Joined || evidence.Nonce == "" || evidence.Leader != (execproc.ProcessIdentity{}) || len(evidence.Owned) != 0 {
			o.cohort.t.Error("proven NotStarted finish lacked acknowledged registration and empty drain")
		}
		cert.Finished = true
	}
	return nil
}

type startEngine struct {
	real  executor.RuntimeEngine
	trace *startTransport
}

func (e startEngine) Execute(ctx context.Context, lease executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	s := e.trace.cohort
	s.mu.Lock()
	cert := s.certs[lease.TaskID]
	cert.Attempts++
	mode, attempts := cert.Mode, cert.Attempts
	s.mu.Unlock()
	if mode == "proven" {
		if attempts != 1 {
			s.t.Error("proven NotStarted engine attempt repeated")
			return gate.StageOutput{}, errors.New("repeated fixture launch")
		}
		if err := s.checkTargetLaunch(ctx, lease); err != nil {
			e.trace.fail("engine.Execute", err.Error())
			return gate.StageOutput{}, err
		}
	} else if mode != "peer" {
		// Fix-owned negative control: a diagnostic copy cannot mint trusted
		// launch proof, even when it claims no start or a joined child.
		if _, err := e.real.Execute(ctx, lease, ws); err != nil {
			return gate.StageOutput{}, err
		}
		evidence := &execproc.ProcessEvidence{Nonce: "diagnostic-only", NotStarted: mode == "unproven", Joined: mode == "post-start", DrainKnown: true}
		return gate.StageOutput{}, &execproc.StartFailureError{Err: os.ErrNotExist, Evidence: evidence}
	}
	output, err := e.real.Execute(ctx, lease, ws)
	if mode == "proven" {
		var cause *execproc.StartFailureError
		trusted := errors.As(err, &cause) && cause.Proof() != nil && errors.Is(err, os.ErrNotExist)
		s.mu.Lock()
		cert.TrustedCause = trusted
		s.mu.Unlock()
		if !trusted {
			s.t.Error("proven NotStarted typed cause was not preserved")
		}
		return output, err
	}
	if err != nil {
		return output, err
	}
	if err := startWrite(filepath.Join(ws.RootDir, "answer.txt"), []byte("retained neighboring result\n"), 0600); err != nil {
		return output, err
	}
	if err := startGit(ctx, ws.RootDir, "add", "answer.txt"); err != nil {
		return output, err
	}
	return output, startGit(ctx, ws.RootDir, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "result")
}

type startLog struct {
	slog.Handler
	cohort *startCohort
}

func (h startLog) Handle(ctx context.Context, record slog.Record) error {
	var task string
	var cause error
	record.Attrs(func(a slog.Attr) bool {
		if a.Key == "task_id" {
			task = a.Value.String()
		}
		if a.Key == "error" || a.Key == "cause" {
			cause, _ = a.Value.Any().(error)
		}
		return true
	})
	if record.Message == "task outcome handled" {
		h.cohort.mu.Lock()
		if cert := h.cohort.certs[task]; cert != nil && cert.Mode == "proven" {
			var diagnostic *executor.ExecutionFailureError
			cert.TypedCause = errors.As(cause, &diagnostic) && diagnostic.Reason == string(runfailure.StartExecutableNotFound) && errors.Is(cause, os.ErrNotExist)
		}
		h.cohort.mu.Unlock()
	}
	if task != "" && (record.Message == "worker run failed" || record.Message == "task execution timed out") {
		h.cohort.observeRunError(task, record.Message, cause)
	}
	return h.Handler.Handle(ctx, record)
}

// Darwin excludes OpenFile FIFOs from Go's netpoller. Wait on the descriptors
// explicitly, retaining nonblocking, interruptible opens and partial transfers.
func startFIFOTransfer(ctx context.Context, file *os.File, data []byte, write bool) error {
	deadline, ok := ctx.Deadline()
	if !ok {
		return errors.New("FIFO transfer requires the barrier deadline")
	}
	wake, signal, err := os.Pipe()
	if err != nil {
		return err
	}
	defer func() { _ = wake.Close(); _ = signal.Close() }() // Owned cancellation descriptors only.
	stop := context.AfterFunc(ctx, func() { _, _ = signal.Write([]byte{1}) })
	defer stop()
	descriptor := func(file *os.File) (int32, error) {
		raw, err := file.SyscallConn()
		if err != nil {
			return 0, err
		}
		var fd int32
		var invalid bool
		err = raw.Control(func(value uintptr) {
			if value > math.MaxInt32 {
				invalid = true
				return
			}
			fd = int32(value)
		})
		if invalid {
			return 0, errors.New("FIFO descriptor exceeds poll range")
		}
		return fd, err
	}
	fd, err := descriptor(file)
	if err != nil {
		return err
	}
	wakeFD, err := descriptor(wake)
	if err != nil {
		return err
	}
	events := int16(unix.POLLIN)
	if write {
		events = unix.POLLOUT
	}
	poll := []unix.PollFd{{Fd: fd, Events: events}, {Fd: wakeFD, Events: unix.POLLIN}}
	for offset := 0; offset < len(data); {
		if err := ctx.Err(); err != nil {
			return err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return context.DeadlineExceeded
		}
		_, err := unix.Poll(poll, int((remaining+time.Millisecond-1)/time.Millisecond))
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if poll[0].Revents&(unix.POLLERR|unix.POLLHUP|unix.POLLNVAL) != 0 {
			return errors.New("FIFO poll reported a closed or invalid descriptor")
		}
		if poll[0].Revents&events == 0 {
			continue
		}
		var n int
		if write {
			n, err = file.Write(data[offset:])
		} else {
			n, err = file.Read(data[offset:])
		}
		offset += n
		if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// FIFO acknowledgments are emitted by the actual warmed engine process. Both
// ends are test-owned; read/write opens avoid an uninterruptible open on failure.
func startPeerBody(t *testing.T, ctx context.Context, tr *startTransport, dir string) string {
	t.Helper()
	open := func(name string) *os.File {
		path := filepath.Clean(filepath.Join(dir, name))
		if err := syscall.Mkfifo(path, 0600); err != nil {
			t.Fatal(err)
		}
		file, err := os.OpenFile(filepath.Clean(path), os.O_RDWR|syscall.O_NONBLOCK, 0600)
		if err != nil {
			t.Fatal(err)
		}
		return file
	}
	ready, release := open("ready"), open("release")
	tr.cohort.fifos[tr.worker] = ready.Name()
	done := startPeerIO(ctx, tr.started, tr.cohort.peers, startBarrierBudget,
		func(ctx context.Context, data []byte) error { return startFIFOTransfer(ctx, ready, data, false) },
		func(ctx context.Context, data []byte) error { return startFIFOTransfer(ctx, release, data, true) },
		func(err error) {
			if err != nil {
				tr.fail("fifo_ready", fmt.Sprintf("FIFO %s readiness receipt failed: %v", ready.Name(), err))
				return
			}
			tr.entered.Store(true)
			tr.cohort.entered <- tr.worker
		},
		func(err error) {
			tr.fail("fifo_release", fmt.Sprintf("FIFO %s release failed: %v", release.Name(), err))
		},
	)
	t.Cleanup(func() {
		_ = ready.Close() // Closing the owned descriptors unblocks a failed engine's reader.
		_ = release.Close()
		startWait(t, context.Background(), done, "peer FIFO join")
	})
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }
	return fmt.Sprintf("#!/bin/sh\nset -eu\nprintf 'ready\\n' > %s\nIFS= read -r finish < %s\nprintf 'fixture result\\n'\n", quote(ready.Name()), quote(release.Name()))
}

// The neighboring completion control needs only an accepted fixture gate;
// neither launch disposition nor terminal reporting is replaced by this port.
type startGates struct{}

func (startGates) RunGates(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
	return &gate.RunResult{Accepted: true}, nil
}

func startGit(ctx context.Context, root string, args ...string) error {
	//nolint:gosec // G702: fixed Git program, test-owned repository/workspace, and fixture-only argv; no shell or operator checkout.
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root, "-c", "core.hooksPath=/dev/null"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("fixture git: %w: %s", err, out)
	}
	return nil
}

func TestWorkerHardeningStartCompanion(t *testing.T) {
	if os.Getenv("GO_WORKER_HARDENING_ACTIVE") != "1" {
		t.Skip("active only through the isolated race capstone")
	}
	defer func() {
		if problem := recover(); problem != nil {
			t.Fatalf("start companion panic: %v", problem)
		}
	}()
	root := os.Getenv("WEFT_PROJECT_ROOT")
	if os.Getenv("GO_WEFT_TEST_ISOLATED") != "1" || os.Getenv("WEFT_HOME") != filepath.Join(os.Getenv("HOME"), ".weft") {
		t.Fatal("start companion requires isolated runtime bootstrap")
	}
	// Refuse a caller checkout before opening any fixture path. Resolve both
	// sides so temporary-directory aliases cannot change the containment check.
	temporary, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		t.Fatal("start companion temporary directory cannot be resolved", err)
	}
	canonicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal("start companion root cannot be resolved", err)
	}
	rel, err := filepath.Rel(temporary, canonicalRoot)
	if err != nil || !filepath.IsLocal(rel) || rel == "." {
		t.Fatal("start companion root is not a private temporary project")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := newStartCohort(t)
	s.ctx = ctx
	t.Cleanup(s.logTargetTiming)
	data, err := startRead(filepath.Join(root, "start-oracle.json"))
	if err != nil {
		t.Fatal(err)
	}
	var modes map[string]string
	if err := json.Unmarshal(data, &modes); err != nil || len(modes) != 10 {
		t.Fatal("independent start cohort missing", err)
	}
	for task, mode := range modes {
		s.certs[task] = &startCertificate{TaskID: task, Mode: mode}
	}
	logger := slog.Default()
	writer, flags := log.Writer(), log.Flags()
	// A wrapped default handler would write through log back into this wrapper
	// after SetDefault installs its bridge. Use a fully initialized direct sink.
	handler := slog.NewTextHandler(os.Stderr, nil)
	slog.SetDefault(slog.New(startLog{Handler: handler, cohort: s}))
	defer func() {
		slog.SetDefault(logger)
		log.SetOutput(writer)
		log.SetFlags(flags)
	}()
	source, pool := filepath.Join(t.TempDir(), "source"), t.TempDir()
	if err := os.Mkdir(filepath.Clean(source), 0700); err != nil {
		t.Fatal(err)
	}
	// t.TempDir creates its directories with the process umask; the managed
	// provisioner admits only an owner-only base directory.
	if err := os.Chmod(filepath.Clean(pool), 0700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", "fixture"}} {
		if err := startGit(ctx, source, args...); err != nil {
			t.Fatal(err)
		}
	}
	results := make([]chan error, 8)
	joined := false
	for i := range 8 {
		trace := &startTransport{cohort: s, worker: i, started: make(chan time.Time, 1)}
		leaser, reporter, lifecycle, router := startNativeBackend(t, trace)
		engines := []string{"engine-peer"}
		if i == 0 {
			engines = []string{"engine-start", "engine-unproven", "engine-post-start"}
		}
		identity := worker.WorkerIdentity{WorkerID: fmt.Sprintf("start-%d", i), Engines: engines, MaxParallel: 1, Labels: map[string]string{worker.ProjectRootLabel: root, public.ProcessDrainWorkspaceLabel: public.ProcessDrainWorkspaceLeaseIsolated}}
		binary := filepath.Join(t.TempDir(), "engine")
		if i == 0 {
			binary = filepath.Join(filepath.Dir(binary), "429-start-engine")
		}
		body := "#!/bin/sh\nset -eu\nprintf 'fixture result\\n'\n"
		if i != 0 {
			body = startPeerBody(t, ctx, trace, filepath.Dir(binary))
		}
		executortest.WriteFakeEngine(t, binary, body)
		controlBinary := filepath.Join(filepath.Dir(binary), "control-engine")
		executortest.WriteFakeEngine(t, controlBinary, "#!/bin/sh\nset -eu\nprintf 'control result\\n'\n")
		registry := iexecutor.NewExecutorRegistry()
		registry.RegisterAdapter("fixture", func(cfg iexecutor.ExecutorConfig) (iexecutor.Executor, error) {
			path := binary
			if cfg.Name == "engine-unproven" || cfg.Name == "engine-post-start" {
				path = controlBinary
			}
			return &cliexec.CLIExecutor{Binary: path, AdapterKind: "fixture", Stdin: true, Verbosity: executor.VerbosityQuiet, Timeout: startAttemptBudget}, nil
		})
		var configs []iexecutor.ExecutorConfig
		for _, name := range engines {
			configs = append(configs, iexecutor.ExecutorConfig{Name: name, Adapter: "fixture", Model: "fixture-model", MaxConcurrent: 1})
		}
		if err := registry.LoadFromConfig(configs); err != nil {
			t.Fatal(err)
		}
		factory := runcomposition.EngineFactoryFromRegistry(registry)
		wrapped := func(name string) (executor.RuntimeEngine, error) {
			if !slices.Contains(engines, name) {
				return nil, errors.New("start grant violates registered engine inventory")
			}
			engine, err := factory(name)
			return startEngine{engine, trace}, err
		}
		provisioner, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: pool, SourceRoot: source})
		if err != nil {
			t.Fatal(err)
		}
		capabilities := runcomposition.NewCapabilities(router)
		original := capabilities.ProcessObserverFactory
		capabilities.ProcessObserverFactory = func(ctx context.Context, binding executor.LeaseBinding) (execproc.ProcessObserver, error) {
			observer, err := original(ctx, binding)
			if err != nil {
				trace.fail(public.MethodWorkerProcessRecord, "observer setup: "+err.Error())
				return nil, err
			}
			return startObserver{observer, s, binding.TaskID, binary, trace}, nil
		}
		loop := worker.NewWorkerLoop(leaser, reporter, lifecycle, wrapped, provisioner, startGates{}, identity, 1, time.Millisecond, 250*time.Millisecond)
		capabilities.ConfigurePool(loop)
		done := make(chan error, 1)
		results[i] = done
		go func() {
			err := loop.Run(ctx)
			reason := "returned before cohort cancellation"
			if err != nil {
				reason = err.Error()
			}
			trace.fail("worker loop exit", reason)
			done <- err
		}()
		t.Cleanup(func() {
			if joined {
				return
			}
			cancel()
			if err := startWait(t, context.Background(), done, "failed cohort worker cleanup"); err != nil && !errors.Is(err, context.Canceled) {
				t.Error("start worker failed", err)
			}
		})
	}
	startAwait(t, ctx, s, s.ready, "eight native registrations")
	s.openStartGate(t, s.admit[1])
	for peer := 1; peer < len(s.admit); peer++ {
		if err := s.advancePeer(ctx, peer, startBarrierBudget); err != nil {
			t.Fatal(err)
		}
	}
	for range 3 {
		if startAwait(t, ctx, s, s.settled, "ordinary Fail receipt") != 0 {
			t.Fatal("peer completed before target settlement frontier")
		}
	}
	if startAwait(t, ctx, s, s.permits, "target permit and subsequent poll") != 0 {
		t.Fatal("target permit receipt missing")
	}
	s.openStartGate(t, s.peers)
	for range 7 {
		if startAwait(t, ctx, s, s.settled, "neighbor completion") == 0 {
			t.Fatal("target reported a second terminal outcome")
		}
	}
	for range 7 {
		startAwait(t, ctx, s, s.permits, "neighbor permit return")
	}
	cancel()
	for _, done := range results {
		if err := startWait(t, t.Context(), done, "joined worker"); err != nil && !errors.Is(err, context.Canceled) {
			t.Error("start worker failed", err)
		}
	}
	joined = true
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure != nil {
		t.Fatal(s.failure)
	}
	for i := 1; i < 8; i++ {
		if s.rolling[i] == 0 {
			t.Error("peer did not renew on the shared native store")
		}
	}
	certificates := make([]startCertificate, 0, 10)
	for _, cert := range s.certs {
		if cert.Attempts != 1 || cert.Grants != 1 || cert.Reports != 1 {
			t.Error("proven NotStarted engine attempt repeated")
		}
		if cert.Mode == "peer" {
			if cert.Completes != 1 || cert.Fails != 0 {
				t.Error("neighboring start control failed")
			}
		} else if cert.Fails != 1 || cert.Completes != 0 {
			t.Error("start ordinary Fail was not accepted exactly once")
		} else if cert.Mode == "proven" {
			if !cert.Registered || !cert.Finished || !cert.TrustedCause || !cert.TypedCause || !strings.HasPrefix(cert.Reason, string(runfailure.StartExecutableNotFound)+":") {
				t.Error("proven NotStarted typed cause was not preserved")
			}
		} else if !strings.HasPrefix(cert.Reason, "ENGINE_CRASH:") {
			t.Error("unproven or post-start diagnostic changed its ordinary outcome")
		}
		certificates = append(certificates, *cert)
	}
	startJSON(t, filepath.Join(root, "start-ledger.json"), certificates)
	startJSON(t, os.Getenv("GO_WORKER_HARDENING_RECEIPT"), struct {
		Arm, Evidence                string
		Workers, Completed, Renewals int
		Store                        string
	}{"A/Start", "Composed", 8, 7, s.totalRenewals, filepath.Join(root, ".weft", "sdlc.db")})
}
