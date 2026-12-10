//go:build unix

package pluginserver

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

type concurrencyExecution struct {
	Binding executor.LeaseBinding
	Root    string
	PIDs    [2]int
	Release chan struct{}
	Exited  chan struct{}
}
type concurrencyEngine struct {
	bridge    *concurrencyBridge
	ready     chan *concurrencyExecution
	markerDir string
	mu        sync.Mutex
	active    int
	peak      int
}

func concurrencyInvocationMarker(root, executionID, markerDir string) string {
	if markerDir == "" {
		return filepath.Join(root, "invocation")
	}
	key := sha256.Sum256([]byte(root + "\x00" + executionID))
	return filepath.Join(markerDir, fmt.Sprintf("%x", key))
}

type concurrencyPIDWriter struct {
	mu     sync.Mutex
	buffer string
	ready  chan [2]int
	failed chan error
	once   sync.Once
}

func (w *concurrencyPIDWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buffer += string(p)
	if lineEnd := strings.IndexByte(w.buffer, '\n'); lineEnd >= 0 {
		fields := strings.Fields(w.buffer[:lineEnd])
		if len(fields) < 2 {
			w.once.Do(func() { w.failed <- fmt.Errorf("incomplete owned process PID output: %q", w.buffer) })
		} else {
			a, errA := strconv.Atoi(fields[0])
			b, errB := strconv.Atoi(fields[1])
			w.once.Do(func() {
				if errA != nil || errB != nil || a <= 1 || b <= 1 {
					w.failed <- fmt.Errorf("invalid owned process PIDs: %q %q", fields[0], fields[1])
					return
				}
				w.ready <- [2]int{a, b}
			})
		}
	}
	return len(p), nil
}
func (e *concurrencyEngine) Execute(ctx context.Context, lease executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	e.mu.Lock()
	e.active++
	e.peak = max(e.peak, e.active)
	e.mu.Unlock()
	defer func() { e.mu.Lock(); e.active--; e.mu.Unlock() }()
	binding, _ := executor.LeaseBindingFromContext(ctx)
	run := &concurrencyExecution{Binding: binding, Root: ws.RootDir, Release: make(chan struct{}), Exited: make(chan struct{})}
	writer := &concurrencyPIDWriter{ready: make(chan [2]int, 1), failed: make(chan error, 1)}
	// AC 1/9: a real observed child requires a real identity census probe.
	processCtx, cancel := context.WithCancel(execproc.WithProcessIdentityProbe(ctx, procidentity.ExecutionProbe{}))
	defer cancel()
	result := make(chan execproc.Result, 1)
	go func() {
		result <- execproc.Run(processCtx, execproc.Spec{Binary: "/bin/sh", Args: []string{"-c", "sleep 600 & echo $$ $!; wait"}, Dir: ws.RootDir, StdoutTee: writer, WaitDelay: time.Second})
	}()
	select {
	case run.PIDs = <-writer.ready:
	case res := <-result:
		return gate.StageOutput{}, fmt.Errorf("owned process exited before PID startup: class=%v exit=%d error=%v", res.Class, res.ExitCode, res.Err)
	case err := <-writer.failed:
		cancel()
		<-result
		return gate.StageOutput{}, err
	case <-ctx.Done():
		<-result
		return gate.StageOutput{}, ctx.Err()
	}
	if err := os.WriteFile(concurrencyInvocationMarker(ws.RootDir, binding.ExecutionID, e.markerDir), []byte(binding.ExecutionID), 0600); err != nil {
		cancel()
		<-result
		return gate.StageOutput{}, err
	}
	e.ready <- run
	select {
	case <-run.Release:
		cancel()
	case <-ctx.Done():
	}
	<-result
	close(run.Exited)
	e.bridge.mu.Lock()
	old := e.bridge.fault == binding.ExecutionID
	e.bridge.mu.Unlock()
	if old {
		<-e.bridge.oldDrain
	}
	if ctx.Err() == nil && ws.Mode == executor.ModeWorktree {
		// The fake managed executor delivers its marker on the lease branch.
		for _, args := range [][]string{{"add", "--", "invocation"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "fixture invocation"}} {
			cmd := exec.CommandContext(ctx, "git", append([]string{"-C", ws.RootDir}, args...)...)
			if output, err := cmd.CombinedOutput(); err != nil {
				return gate.StageOutput{}, fmt.Errorf("commit fixture invocation: %w: %s", err, output)
			}
		}
	}
	return gate.StageOutput{Data: "scripted success"}, nil
}

type concurrencyGates struct {
	mu         sync.Mutex
	executions []string
	roots      map[string]string
	mode       executor.WorkspaceMode
	markerDir  string
}

func (g *concurrencyGates) RunGates(ctx context.Context, names []string, stage gate.StageOutput) (*gate.RunResult, error) {
	binding, _ := executor.LeaseBindingFromContext(ctx)
	g.mu.Lock()
	g.executions = append(g.executions, binding.ExecutionID)
	input, ok := stage.Data.(worker.WorkflowGateInput)
	if !ok {
		g.mu.Unlock()
		return nil, errors.New("gate workspace input missing")
	}
	if g.roots == nil {
		g.roots = map[string]string{}
	}
	g.roots[binding.ExecutionID] = input.Root
	g.mu.Unlock()
	marker, err := os.ReadFile(concurrencyInvocationMarker(input.Root, binding.ExecutionID, g.markerDir))
	if err != nil || string(marker) != binding.ExecutionID {
		return nil, errors.New("gate workspace marker did not match execution")
	}
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "--show-toplevel")
	if g.mode == executor.ModeTmpdir {
		cmd = exec.CommandContext(ctx, "pwd", "-P")
	}
	cmd.Dir = input.Root
	cwd, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(cwd)) != input.Root {
		return nil, errors.New("gate workspace cwd mismatch")
	}
	out := &gate.RunResult{Accepted: true}
	for _, name := range names {
		out.Results = append(out.Results, gate.GateResult{GateName: name, Passed: true})
	}
	return out, nil
}
func concurrencyAlive(pid int) bool { return pid > 1 && syscall.Kill(pid, 0) == nil }

func TestWorkerPathConcurrencyComposed(t *testing.T) {
	t.Run("PermitPlateau", testConcurrencyPermitPlateau)
	t.Run("LossFencesExpiredGrant", testConcurrencyLossExpiryRegrant)
	t.Run("HungRenewalFencesExpiredGrant", testConcurrencyHungRenewalExpiresRegrant)
	t.Run("NonManagedExpiryRegrant", func(t *testing.T) { testCrashedHolderExpiresAndIssuesNextGeneration(t, true) })
	t.Run("NonManagedComposedExpiryRegrant", func(t *testing.T) {
		processRecoveryFixtureHost(t)
		testConcurrencyExpiryRegrant(t, concurrencyLeaseDuration, executor.LeaseLossRenewalUnavailable, false, executor.ModeTmpdir)
	})
	t.Run("RedispatchLockAdoption", testConcurrencyRedispatch)
	t.Run("PermanentCancellationQueueEvidence", testConcurrencyPermanentCancellation)
}
func testConcurrencyLossExpiryRegrant(t *testing.T) {
	testConcurrencyExpiryRegrant(t, concurrencyLeaseDuration, executor.LeaseLossRenewalUnavailable, false, executor.ModeWorktree)
}
func testConcurrencyHungRenewalExpiresRegrant(t *testing.T) {
	testConcurrencyExpiryRegrant(t, 4*time.Second, executor.LeaseLossExpired, true, executor.ModeWorktree)
}
func testConcurrencyExpiryRegrant(t *testing.T, validity time.Duration, reason executor.LeaseLossReason, hang bool, mode executor.WorkspaceMode) {
	f := newConcurrencyFixture(t)
	f.bridge.leaseDuration, f.bridge.hangRenewal = validity, hang
	a, b := f.create("lost task"), f.create("healthy task")
	managed := mode == executor.ModeWorktree
	f.timers = newConcurrencyTimers("")
	if hang {
		f.timers.task = a
	}
	gates := &concurrencyGates{mode: mode}
	engine, stop := concurrencyStartWithWorkspace(t, f, gates, mode)
	f.enqueueWithWorkspace(a, mode)
	first := concurrencyWait(t, engine.ready, "two-live-acquisitions: first engine not ready")
	var watchdog chan struct{}
	if hang {
		watchdog = f.timers.currentWatchdog(t, first.Binding.ExecutionID)
	}
	f.enqueueWithWorkspace(b, mode)
	second := concurrencyWait(t, engine.ready, "two-live-acquisitions: second engine not ready before first release")
	old, healthy := first, second
	if old.Binding.TaskID != a {
		old, healthy = second, first
	}
	if old.Binding.TaskID != a || healthy.Binding.TaskID != b || old.Binding.ExecutionID == healthy.Binding.ExecutionID {
		t.Fatal("two-live-acquisitions: acquisition identity mismatch")
	}
	if old.Root == healthy.Root || old.Root == f.source || healthy.Root == f.source {
		t.Fatal("isolated-workspaces: distinct roots not observed")
	}
	for _, run := range []*concurrencyExecution{old, healthy} {
		if !concurrencyAlive(run.PIDs[0]) || !concurrencyAlive(run.PIDs[1]) || syscall.Kill(-run.PIDs[0], 0) != nil {
			t.Fatal("process instrument: live leader and child not observed")
		}
		data, err := os.ReadFile(concurrencyInvocationMarker(run.Root, run.Binding.ExecutionID, engine.markerDir))
		if err != nil || string(data) != run.Binding.ExecutionID {
			t.Fatal("workspace instrument: invocation marker mismatch")
		}
	}
	for _, id := range []string{a, b} {
		sessions := f.sessions(id)
		if len(sessions) != 1 || string(sessions[0].Status) != "active" || sessions[0].Metadata["lease_execution_id"] == "" {
			t.Fatalf("session instrument: acquisition not bound: %+v", sessions)
		}
	}

	for _, id := range []string{a, b} {
		var page struct {
			Items []map[string]any `json:"items"`
		}
		f.read("tasks", "list_queue", map[string]any{"all_projects": true, "task_id": id}, &page)
		if len(page.Items) != 1 || page.Items[0]["state"] != "leased" || page.Items[0]["terminal_at"] != nil || page.Items[0]["lease_holder"] != "concurrency-worker" {
			t.Fatal("two-live-acquisitions: public lease evidence missing")
		}
	}
	var pulse hostproto.WorkerLivenessResult
	f.read("daemon", hostproto.MethodWorkerLiveness, hostproto.WorkerLivenessParams{ProjectRoot: f.source}, &pulse)
	if !pulse.Found || pulse.WorkerID != "concurrency-worker" || pulse.LastSeen == nil {
		t.Fatal("worker liveness instrument: registered pulse missing")
	}
	baseCommit := ""
	if managed {
		baseCommit = concurrencyCheckWorktrees(t, f)
	}
	f.bridge.mu.Lock()
	bootstrap := map[string]bool{}
	for _, renewal := range f.bridge.renewals {
		bootstrap[renewal.Binding.ExecutionID] = true
	}
	f.bridge.mu.Unlock()
	if !bootstrap[old.Binding.ExecutionID] || !bootstrap[healthy.Binding.ExecutionID] {
		t.Fatal("renewal instrument: successful bootstrap controls missing")
	}
	holding := f.lock(a)
	if holding == nil || strconv.FormatInt(holding.Generation, 10) != old.Binding.Lease.Generation || holding.TaskID != a || holding.QueueID != old.Binding.Lease.Token || holding.Root != f.source || holding.LockerID != "concurrency-worker" {
		t.Fatalf("lock instrument: old acquisition missing: %+v", holding)
	}
	f.bridge.mu.Lock()
	f.bridge.fault = old.Binding.ExecutionID
	f.bridge.mu.Unlock()
	f.pulse()
	suppressed := concurrencyWait(t, f.bridge.suppressed, "heartbeat suppression: selected renewal not reached")
	if hang {
		if !suppressed.Equal(old.Binding) || watchdog != f.timers.currentWatchdog(t, old.Binding.ExecutionID) {
			t.Fatal("hung renewal did not retain the selected acquisition's managed-entry watchdog")
		}
		close(watchdog)
		t.Log("fired the selected hung renewal watchdog")
	}
	loss := concurrencyWait(t, f.bridge.lossAck, "loss handler: acknowledgement missing")
	if loss.ExecutionID != old.Binding.ExecutionID || loss.Reason != reason {
		t.Fatalf("loss handler: wrong acquisition/reason: %+v", loss)
	}
	sessions := f.sessions(a)
	if len(sessions) != 1 || string(sessions[0].Status) != "revoked" || sessions[0].EndedAt == nil || sessions[0].Metadata["lease_execution_id"] != old.Binding.ExecutionID || sessions[0].Metadata["lease_loss_reason"] != string(reason) {
		t.Fatalf("loss handler session evidence: %+v", sessions)
	}
	concurrencyWait(t, old.Exited, "lost-process-group-gone: process group still live")
	concurrencyEventually(t, "lost-process-group-gone: process group still live", func() bool {
		return !concurrencyAlive(old.PIDs[0]) && !concurrencyAlive(old.PIDs[1]) && syscall.Kill(-old.PIDs[0], 0) == syscall.ESRCH
	})
	if !concurrencyAlive(healthy.PIDs[0]) {
		t.Fatal("process instrument: healthy process unexpectedly gone")
	}
	if hang {
		providerCtx := executor.WithLeaseBinding(t.Context(), old.Binding)
		if refused, err := f.bridge.b.ownerLeaser().CheckLeaseRef(providerCtx, old.Binding.Lease); err != nil || refused != "" {
			t.Fatalf("worker expiry was masked by provider loss: reason=%s err=%v", refused, err)
		}
		f.bridge.mu.Lock()
		var confirmed worker.LeaseRenewal
		for _, renewal := range f.bridge.renewals {
			if renewal.Binding.ExecutionID == old.Binding.ExecutionID {
				confirmed = renewal.Reply
			}
		}
		f.bridge.mu.Unlock()
		if confirmed.ExpiresAt.IsZero() || !f.bridge.clock.read().Equal(confirmed.ServerTime) || !f.bridge.clock.read().Before(confirmed.ExpiresAt) {
			t.Fatal("provider clock expired before the worker watchdog")
		}
		t.Logf("worker acknowledged %s while provider time %s remains before stored expiry %s", loss.Reason, f.bridge.clock.read(), confirmed.ExpiresAt)
	}
	f.bridge.clock.advance(validity / 2)
	f.pulse()
	concurrencyEventually(t, "healthy renewal: current clock not acknowledged", func() bool {
		f.bridge.mu.Lock()
		defer f.bridge.mu.Unlock()
		for _, r := range f.bridge.renewals {
			if r.Binding.TaskID == b && !r.Reply.ServerTime.Before(f.bridge.clock.read()) {
				return true
			}
		}
		return false
	})

	concurrencyEventually(t, "pre-expiry poll: NO_TASKS lease poll not observed before expiry", func() bool {
		f.bridge.mu.Lock()
		defer f.bridge.mu.Unlock()
		for _, event := range f.bridge.journal {
			if event.Method == daemonproto.MethodWorkerLease && event.At.Equal(f.bridge.clock.read()) && strings.Contains(event.Error, "NO_TASKS") {
				if len(f.bridge.grants) != 2 {
					t.Fatal("pre-expiry regrant: active lease acquired early")
				}
				return true
			}
		}
		return false
	})
	f.bridge.clock.advance(validity/2 + time.Second)
	winners := []*concurrencyExecution{healthy}
	wantCompletions := map[string]int{b: 1}
	wantAudits := map[string][]string{a: nil, b: {"passed"}}
	if managed {
		// A background poll can sample the clock before the advance and
		// record its NO_TASKS reply after it. Start a fresh allocation
		// poll and wait for the decision if a background poll owns the sweep.
		concurrencyEventually(t, "post-expiry allocation did not commit effect custody", func() bool {
			grant, err := f.bridge.b.ownerLeaser().LeaseTask(t.Context())
			if grant != nil || !errors.Is(err, sqlite.ErrQueueEmpty) {
				t.Fatalf("expired managed poll admitted work or failed: %v", err)
			}
			var state string
			err = f.store.DB().QueryRow("SELECT external_effect_recovery_state FROM task_queue WHERE id=?", old.Binding.Lease.Token).Scan(&state)
			if err != nil {
				t.Fatal(err)
			}
			return state == "held"
		})
		assertEffectHoldReason(t, f.store, old.Binding.Lease.Token, "unsettled_invocation")
		f.bridge.mu.Lock()
		grants := len(f.bridge.grants)
		f.bridge.mu.Unlock()
		if grants != 2 {
			t.Fatal("expired managed grant was replaced")
		}
		retained := f.lock(a)
		if retained == nil || strconv.FormatInt(retained.Generation, 10) != old.Binding.Lease.Generation {
			t.Fatal("expiry changed the retained completion-lock generation")
		}
	} else {
		winners = append(winners, concurrencyWaitForSuccessor(t, f, engine, old))
		wantCompletions[a] = 1
		wantAudits[a] = []string{"passed"}
	}
	f.bridge.drainOld()
	pending := map[string]bool{}
	for _, run := range winners {
		pending[run.Binding.ExecutionID] = true
		close(run.Release)
	}
	for range winners {
		commit := concurrencyWait(t, f.bridge.committed, "winner completes: terminal commit missing")
		if !pending[commit.Binding.ExecutionID] {
			t.Fatal("unexpected acquisition reported a terminal outcome")
		}
		delete(pending, commit.Binding.ExecutionID)
		f.bridge.mu.Lock()
		for _, event := range f.bridge.journal {
			if event.Method == "unlock-entry" && event.Binding.ExecutionID == commit.Binding.ExecutionID {
				t.Error("terminal barrier: deferred unlock ran before acknowledgement")
			}
		}
		f.bridge.mu.Unlock()
		concurrencyAcknowledge(t, f, commit)
	}
	for id := range wantCompletions {
		concurrencyEventually(t, "winner completes: completed task status missing", func() bool { return f.task(id).Status == "completed" })
	}
	if managed && f.task(a).Status == "completed" {
		t.Fatal("expired acquisition completed")
	}
	stop()
	gates.mu.Lock()
	calls := append([]string(nil), gates.executions...)
	gates.mu.Unlock()
	if len(calls) != len(winners) {
		t.Fatalf("post-loss gate writes: got %d evaluations, want %d", len(calls), len(winners))
	}
	for _, execution := range calls {
		if execution == old.Binding.ExecutionID {
			t.Fatal("post-loss gate writes: retired execution evaluated a gate")
		}
	}

	f.bridge.mu.Lock()
	grantCount, lossCount := len(f.bridge.grants), len(f.bridge.losses)
	journal := append([]concurrencyWire(nil), f.bridge.journal...)
	f.bridge.mu.Unlock()
	if grantCount != len(winners)+1 {
		t.Fatalf("execution ledger: grants=%d, want %d", grantCount, len(winners)+1)
	}
	if lossCount != 1 {
		t.Fatalf("healthy lease loss: count=%d", lossCount)
	}
	if hang {
		lost := false
		for _, event := range journal {
			if event.Method == daemonproto.MethodWorkerLeaseLost+"-entry" {
				var report daemonproto.WorkerLeaseLostParams
				if err := json.Unmarshal(event.Params, &report); err != nil {
					t.Fatal(err)
				}
				if report.Loss.ExecutionID == old.Binding.ExecutionID {
					lost = true
				}
			}
			if !lost || event.Binding.ExecutionID != old.Binding.ExecutionID {
				continue
			}
			switch event.Method {
			case hostproto.MethodWorkerProgress, daemonproto.MethodWorkerComplete, daemonproto.MethodWorkerFail, daemonproto.MethodWorkerEscalate, daemonproto.MethodWorkerWorkflowState:
				t.Fatalf("post-expiry report from retired acquisition: %s", event.Method)
			}
		}
		if !lost {
			t.Fatal("expiry report missing from wire journal")
		}
		cmd := exec.Command("git", "-C", old.Root, "rev-parse", "HEAD")
		if output, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(output)) != baseCommit {
			t.Fatalf("expired acquisition committed its invocation: head=%s err=%v", output, err)
		}
	}
	completions := map[string]int{}
	unlocks := 0
	for _, event := range journal {
		if event.Method == daemonproto.MethodWorkerComplete && event.Error == "" {
			completions[event.Binding.TaskID]++
		}
		if event.Method == "unlock-entry" {
			unlocks++
			if event.Binding.ExecutionID == old.Binding.ExecutionID {
				t.Fatal("post-loss unlock: retired execution attempted unlock")
			}
		}
		if event.Method == "audit-entry" && event.Binding.ExecutionID == old.Binding.ExecutionID {
			t.Fatal("post-loss gate writes: retired execution attempted audit")
		}
	}
	if completions[a] != wantCompletions[a] || completions[b] != wantCompletions[b] {
		t.Fatalf("completion ledger: got %v, want %v", completions, wantCompletions)
	}
	if unlocks != len(winners) {
		t.Fatalf("unlock instrument: got %d, want %d", unlocks, len(winners))
	}

	for _, id := range []string{a, b} {
		var page struct {
			Items []map[string]any `json:"items"`
		}
		f.read("tasks", "list_queue", map[string]any{"all_projects": true, "task_id": id}, &page)
		if len(page.Items) != 1 {
			t.Fatal("queue instrument: expected final reused row")
		}
		row := page.Items[0]
		if managed && id == a {
			if row["state"] != "leased" || row["terminal_at"] != nil {
				t.Fatalf("expired grant was not retained: %+v", row)
			}
			continue
		}
		if row["state"] != "terminal" || row["terminal_kind"] != "completed" {
			t.Fatalf("terminal queue: %+v", row)
		}
		for _, field := range []string{"leased_at", "lease_holder", "terminal_at"} {
			if row[field] == nil || row[field] == "" {
				t.Fatalf("terminal queue evidence: empty %s", field)
			}
			if field != "lease_holder" {
				if _, err := time.Parse(time.RFC3339Nano, row[field].(string)); err != nil {
					t.Fatalf("terminal queue evidence: invalid %s: %v", field, err)
				}
			}
		}
	}
	f.auditBijection(wantAudits)
	for _, id := range []string{a, b} {
		sessions := f.sessions(id)
		for _, session := range sessions {
			if string(session.Status) == "active" || session.EndedAt == nil {
				t.Fatal("session closure: terminal session still active")
			}
		}
	}
	text := f.logs.String()
	if !strings.Contains(text, "worker registered") {
		t.Fatal("loss log instrument: registration control missing")
	}
	known := false
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "worker lease revoked") {
			if strings.Contains(line, old.Binding.ExecutionID) && strings.Contains(line, "level=WARN") {
				known = true
			}
			for _, run := range winners {
				if strings.Contains(line, run.Binding.ExecutionID) {
					t.Fatal("winning lease loss: unexpected WARN after joined run")
				}
			}
		}
	}
	if !known {
		t.Fatal("loss log instrument: known loss WARN absent")
	}
}

func concurrencyCheckWorktrees(t *testing.T, f *concurrencyFixture) string {
	t.Helper()
	entries, err := executor.DiscoverManagedWorktrees(t.Context(), f.base, f.source)
	if err != nil || len(entries) != 2 {
		t.Fatalf("isolation record instrument: entries=%v error=%v", entries, err)
	}
	branches := map[string]bool{}
	baseCommit := ""
	common := ""
	for _, entry := range entries {
		if entry.Err != nil || entry.Record == nil {
			t.Fatal("isolation record instrument: invalid managed record")
		}
		r := entry.Record
		if branches[r.Branch] || r.Branch == "" {
			t.Fatal("isolated-workspaces: branch identity shared")
		}
		branches[r.Branch] = true
		for _, check := range []struct {
			args []string
			want string
		}{{[]string{"rev-parse", "HEAD"}, r.BaseCommit}, {[]string{"branch", "--show-current"}, r.Branch}, {[]string{"rev-parse", "--git-common-dir"}, r.CommonDir}} {
			cmd := exec.Command("git", check.args...)
			cmd.Dir = r.RootDir
			out, err := cmd.CombinedOutput()
			if err != nil || strings.TrimSpace(string(out)) != check.want {
				t.Fatalf("checkout identity: command=%v result=%s expected=%s error=%v", check.args, out, check.want, err)
			}
		}
		if baseCommit != "" && (r.BaseCommit != baseCommit || r.CommonDir != common) {
			t.Fatal("isolated-workspaces: source/base identity mismatch")
		}
		baseCommit, common = r.BaseCommit, r.CommonDir
	}
	return baseCommit
}

func concurrencyWaitForSuccessor(t *testing.T, f *concurrencyFixture, engine *concurrencyEngine, old *concurrencyExecution) *concurrencyExecution {
	t.Helper()
	successor := concurrencyWait(t, engine.ready, "prompt-permit-return: successor not admitted before loser drained")
	previous := old.Binding
	next := successor.Binding
	oldGeneration, oldErr := strconv.ParseInt(previous.Lease.Generation, 10, 64)
	nextGeneration, nextErr := strconv.ParseInt(next.Lease.Generation, 10, 64)
	if next.TaskID != previous.TaskID || next.Lease.Token != previous.Lease.Token ||
		next.ExecutionID == previous.ExecutionID || oldErr != nil || nextErr != nil || nextGeneration <= oldGeneration {
		t.Fatalf("same-row-regrant: old=%+v successor=%+v", previous, next)
	}
	reclaimed := f.lock(next.TaskID)
	if reclaimed == nil || reclaimed.Generation != nextGeneration || reclaimed.TaskID != next.TaskID ||
		reclaimed.QueueID != next.Lease.Token || reclaimed.Root != f.source || reclaimed.LockerID != "concurrency-worker" {
		t.Fatal("dead-holder-lock-reclaimed: successor admission refused")
	}
	return successor
}

type concurrencyAvailability struct {
	gates     concurrencyGates
	mu        sync.Mutex
	available bool
}

func (g *concurrencyAvailability) RunGates(ctx context.Context, names []string, out gate.StageOutput) (*gate.RunResult, error) {
	g.mu.Lock()
	available := g.available
	g.mu.Unlock()
	if !available {
		return nil, &gate.EvaluationError{Reason: "transport_failure", Err: errors.New("controlled provider unavailable")}
	}
	return g.gates.RunGates(ctx, names, out)
}
func concurrencyStart(t *testing.T, f *concurrencyFixture, gates executor.GateRunnerIface) (*concurrencyEngine, func()) {
	t.Helper()
	return concurrencyStartWithWorkspace(t, f, gates, executor.ModeWorktree)
}

func concurrencyStartWithWorkspace(t *testing.T, f *concurrencyFixture, gates executor.GateRunnerIface, mode executor.WorkspaceMode) (*concurrencyEngine, func()) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.source, ".weft", "process.yaml"), []byte(concurrencyProcess), 0600); err != nil {
		t.Fatal(err)
	}
	pruneGit(t, f.source, "add", ".weft/process.yaml")
	pruneGit(t, f.source, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-m", "scripted workflow")
	engine := &concurrencyEngine{bridge: f.bridge, ready: make(chan *concurrencyExecution, 8)}
	labels := map[string]string{worker.ProjectRootLabel: f.source}
	var prov executor.Provisioner
	if mode == executor.ModeTmpdir {
		reader, ok := gates.(*concurrencyGates)
		if !ok {
			t.Fatal("tmpdir fixture requires the invocation marker reader")
		}
		// Invocation markers provide attribution and live outside a tmpdir checkout.
		engine.markerDir = t.TempDir()
		reader.markerDir = engine.markerDir
		tmp := t.TempDir()
		if canonical, err := filepath.EvalSymlinks(tmp); err != nil {
			t.Fatal(err)
		} else {
			t.Setenv("TMPDIR", canonical)
		}
		prov = executor.NewTmpdirProvisioner()
		// The non-managed arm proves the re-grant of an expired grant that
		// needs no effect evidence. Project-root registration is that kind;
		// an expired tmpdir grant is held for its retained allocation instead.
		labels[daemonproto.ExternalEffectWorkspaceKindLabel] = daemonproto.ExternalEffectWorkspaceProject
	} else {
		var err error
		prov, err = executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: f.base, SourceRoot: f.source})
		if err != nil {
			t.Fatal(err)
		}
		labels[daemonproto.ExternalEffectWorkspaceKindLabel] = daemonproto.ExternalEffectWorkspaceManaged
		labels[daemonproto.ExternalEffectRuntimeLocatorLabel] = f.base
	}
	loop := worker.NewWorkerLoop(f.bridge, f.bridge, f.bridge, func(string) (executor.RuntimeEngine, error) { return engine, nil }, prov, gates, worker.WorkerIdentity{WorkerID: "concurrency-worker", Engines: []string{concurrencyFixtureEngine}, MaxParallel: 2, Labels: labels}, 2, 10*time.Millisecond, 10*time.Millisecond)
	loop.SetTaskLocker(f.bridge)
	ctx, cancel := context.WithCancel(t.Context())
	ctx = f.timerContext(ctx)
	done := make(chan error, 1)
	go func() { done <- loop.Run(ctx) }()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			f.bridge.drainOld()
			cancel()
			if err := concurrencyWait(t, done, "worker cleanup did not join"); err != nil && !errors.Is(err, context.Canceled) {
				t.Error(err)
			}
		})
	}
	t.Cleanup(stop)
	return engine, stop
}
func concurrencyAcknowledge(t *testing.T, f *concurrencyFixture, commit concurrencyCommit) {
	t.Helper()
	if f.task(commit.Binding.TaskID).LockedBy != "" || f.lock(commit.Binding.TaskID) != nil {
		t.Fatal("terminal-lock-release: retired acquisition still locked before acknowledgement")
	}
	close(commit.Release)
}
func testConcurrencyRedispatch(t *testing.T) {
	f := newConcurrencyFixture(t)
	id := f.create("redispatch task")
	gates := &concurrencyAvailability{}
	engine, stop := concurrencyStart(t, f, gates)
	f.enqueue(id)
	first := concurrencyWait(t, engine.ready, "redispatch instrument: first engine missing")
	close(first.Release)
	escalated := concurrencyWait(t, f.bridge.committed, "redispatch instrument: unavailable escalation did not commit")
	if escalated.Kind != daemonproto.MethodWorkerEscalate {
		t.Fatalf("redispatch instrument: wrong terminal %s", escalated.Kind)
	}
	concurrencyAcknowledge(t, f, escalated)

	gates.mu.Lock()
	gates.available = true
	gates.mu.Unlock()
	f.enqueue(id)
	resumed := concurrencyWait(t, engine.ready, "redispatch admission: completion lock refused")
	if resumed.Binding.Lease.Token == first.Binding.Lease.Token || f.task(id).ClaimedBy != "concurrency-worker" {
		t.Fatal("redispatch admission: reservation not adopted")
	}
	f.bridge.mu.Lock()
	grants := append([]*executor.TaskLease(nil), f.bridge.grants...)
	journal := append([]concurrencyWire(nil), f.bridge.journal...)
	f.bridge.mu.Unlock()
	var recordedEngine string
	for _, event := range journal {
		if event.Method == daemonproto.MethodWorkerEscalate && event.Binding.Equal(first.Binding) && event.Error == "" {
			var params daemonproto.WorkerEscalateParams
			if err := json.Unmarshal(event.Params, &params); err != nil {
				t.Fatal(err)
			}
			recordedEngine = params.Event.Metadata["engine"]
		}
	}
	if recordedEngine == "" {
		t.Fatal("redispatch instrument: acknowledged escalation engine missing")
	}
	for _, lease := range grants {
		if lease.TaskID == id && lease.RequiredEngine != recordedEngine {
			t.Fatalf("redispatch engine: required engine differs from recorded engine: got=%q recorded=%q", lease.RequiredEngine, recordedEngine)
		}
	}
	close(resumed.Release)
	commit := concurrencyWait(t, f.bridge.committed, "redispatch completion: commit missing")
	concurrencyAcknowledge(t, f, commit)
	concurrencyEventually(t, "redispatch completion: task not completed", func() bool { return f.task(id).Status == "completed" })
	stop()
	f.auditBijection(map[string][]string{id: {"unavailable", "passed"}})
	f.bridge.mu.Lock()
	defer f.bridge.mu.Unlock()
	if len(f.bridge.grants) != 2 || len(f.bridge.audits) != 2 {
		t.Fatal("redispatch exactly once: expected two acquisitions and two audit controls")
	}
}
func testConcurrencyPermanentCancellation(t *testing.T) {
	t.Run("managed", func(t *testing.T) { testConcurrencyCancellationWithWorkspace(t, executor.ModeWorktree) })
	t.Run("non_managed", func(t *testing.T) { testConcurrencyCancellationWithWorkspace(t, executor.ModeTmpdir) })
}

func testConcurrencyCancellationWithWorkspace(t *testing.T, mode executor.WorkspaceMode) {
	f := newConcurrencyFixture(t)
	a, b := f.create("permanently cancelled"), f.create("completed control")
	engine, stop := concurrencyStartWithWorkspace(t, f, &concurrencyGates{mode: mode}, mode)
	f.enqueueWithWorkspace(a, mode)
	f.enqueueWithWorkspace(b, mode)
	first := concurrencyWait(t, engine.ready, "cancellation instrument: first acquisition missing")
	second := concurrencyWait(t, engine.ready, "cancellation instrument: control acquisition missing")
	old, healthy := first, second
	if old.Binding.TaskID != a {
		old, healthy = second, first
	}
	f.bridge.mu.Lock()
	f.bridge.fault = old.Binding.ExecutionID
	f.bridge.mu.Unlock()
	concurrencyWait(t, f.bridge.suppressed, "cancellation instrument: selected renewal not reached")
	concurrencyWait(t, f.bridge.lossAck, "permanent cancellation: loss handler not reached")
	concurrencyWait(t, old.Exited, "permanent cancellation: process not joined")
	f.read("tasks", "update", map[string]any{"task_id": a, "status": "cancelled", "agent_id": "*coordinator*"}, nil)
	f.bridge.drainOld()
	close(healthy.Release)
	concurrencyAcknowledge(t, f, concurrencyWait(t, f.bridge.committed, "cancellation control: completion missing"))
	f.bridge.clock.advance(concurrencyLeaseDuration + time.Second)
	managed := mode == executor.ModeWorktree
	if managed {
		concurrencyEventually(t, "permanent cancellation: missing original-grant effect hold", func() bool {
			var held bool
			err := f.store.DB().QueryRowContext(t.Context(), `SELECT EXISTS(SELECT 1 FROM task_queue
				WHERE id=? AND task_id=? AND run_id=? AND external_effect_recovery_state='held'
				AND CAST(json_extract(external_effect_recovery_grant,'$.Generation') AS TEXT)=?
				AND json_extract(external_effect_recovery_grant,'$.Attempt')=run_attempt)`,
				old.Binding.Lease.Token, a, old.Binding.Run.RunID, old.Binding.Lease.Generation).Scan(&held)
			if err != nil {
				t.Fatal(err)
			}
			return held
		})
		assertEffectHoldReason(t, f.store, old.Binding.Lease.Token, "unsettled_invocation")
	} else {
		concurrencyEventually(t, "permanent cancellation: queue not terminal", func() bool {
			var page struct {
				Items []map[string]any `json:"items"`
			}
			f.read("tasks", "list_queue", map[string]any{"all_projects": true, "task_id": a}, &page)
			return len(page.Items) == 1 && page.Items[0]["state"] == "terminal"
		})
	}
	stop()
	if f.task(a).Status != "cancelled" {
		t.Fatal("permanent cancellation: task status changed")
	}
	for _, id := range []string{a, b} {
		var page struct {
			Items []map[string]any `json:"items"`
		}
		f.read("tasks", "list_queue", map[string]any{"all_projects": true, "task_id": id}, &page)
		if len(page.Items) != 1 {
			t.Fatal("terminal queue instrument: expected one dispatch")
		}
		row := page.Items[0]
		state := "terminal"
		want := "completed"
		fields := []string{"leased_at", "lease_holder", "terminal_at"}
		if id == a {
			want = "failed"
		}
		var terminalKind any = want
		if id == a && managed {
			state, terminalKind = "leased", nil
			fields = fields[:2]
			if row["queue_id"] != old.Binding.Lease.Token || row["terminal_at"] != nil {
				t.Fatalf("cancelled task lost its retained queue identity: %+v", row)
			}
		}
		if row["state"] != state || row["terminal_kind"] != terminalKind {
			t.Fatalf("terminal queue outcome: %+v", row)
		}
		for _, field := range fields {
			if row[field] == nil || row[field] == "" {
				t.Fatalf("terminal queue evidence: empty %s", field)
			}
			if field != "lease_holder" {
				if _, err := time.Parse(time.RFC3339Nano, row[field].(string)); err != nil {
					t.Fatalf("terminal queue evidence: invalid %s: %v", field, err)
				}
			}
		}
	}
	f.bridge.mu.Lock()
	defer f.bridge.mu.Unlock()
	if len(f.bridge.grants) != 2 {
		t.Fatal("permanent cancellation: task acquired again")
	}
}

func TestConcurrencyPIDWriterRejectsInvalidPIDs(t *testing.T) {
	t.Parallel()
	for _, input := range []string{"\n", "2\n", "2\n3\n", "invalid 2\n", "2 invalid\n", "0 2\n", "2 -1\n", "1 2\n"} {
		w := &concurrencyPIDWriter{ready: make(chan [2]int, 1), failed: make(chan error, 1)}
		if _, err := w.Write([]byte(input)); err != nil {
			t.Fatal(err)
		}
		select {
		case pids := <-w.ready:
			t.Fatalf("invalid PID receipt authorized signaling: %v", pids)
		default:
		}
		select {
		case <-w.failed:
		default:
			t.Fatalf("invalid PID receipt was not refused: %q", input)
		}
	}
}

func TestConcurrencyEngineReportsStartupFailure(t *testing.T) {
	t.Parallel()
	engine := &concurrencyEngine{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	root := filepath.Join(t.TempDir(), "absent")
	go func() {
		_, err := engine.Execute(ctx, executor.TaskLease{}, &executor.Workspace{RootDir: root})
		done <- err
	}()
	err := concurrencyWait(t, done, "exec startup: failed process did not return before cancellation")
	if ctx.Err() != nil || err == nil || !strings.Contains(err.Error(), "owned process exited before PID startup") {
		t.Fatalf("exec startup: missing immediate failure: %v", err)
	}
}

func testConcurrencyPermitPlateau(t *testing.T) {
	f := newConcurrencyFixture(t)
	f.timers = newConcurrencyTimers("")
	engine, stop := concurrencyStart(t, f, &concurrencyGates{})
	for _, title := range []string{"plateau first", "plateau second"} {
		f.enqueue(f.create(title))
	}
	first := concurrencyWait(t, engine.ready, "plateau instrument: first engine missing")
	second := concurrencyWait(t, engine.ready, "plateau instrument: second engine missing")
	if first.Binding.TaskID == second.Binding.TaskID || !concurrencyAlive(first.PIDs[0]) || !concurrencyAlive(second.PIDs[0]) {
		t.Fatal("plateau instrument: two distinct held live engines missing")
	}
	thirdID := f.create("plateau third")
	f.enqueue(thirdID)
	heartbeatCount := func() int {
		f.bridge.mu.Lock()
		defer f.bridge.mu.Unlock()
		count := 0
		for _, event := range f.bridge.journal {
			if event.Method == hostproto.MethodWorkerHeartbeat && event.Error == "" {
				count++
			}
		}
		return count
	}
	beforeHeartbeats := heartbeatCount()
	pollBlocked := concurrencyPermitWaitProbe(t)
	f.pulse()
	f.pulse()
	concurrencyEventually(t, "plateau instrument: capacity wait and fresh heartbeat cycles missing", func() bool {
		engine.mu.Lock()
		active, peak := engine.active, engine.peak
		engine.mu.Unlock()
		f.bridge.mu.Lock()
		grants := len(f.bridge.grants)
		f.bridge.mu.Unlock()
		if grants > 2 || active > 2 || peak > 2 || len(engine.ready) != 0 {
			unexpected := concurrencyWait(t, engine.ready, "plateau violation: third grant never started its engine")
			if unexpected.Binding.TaskID != thirdID || !concurrencyAlive(unexpected.PIDs[0]) {
				t.Fatal("plateau violation: third live engine control missing")
			}
			engine.mu.Lock()
			t.Logf("plateau violation controls: three held live engines, active=%d peak=%d grants=%d", engine.active, engine.peak, grants)
			engine.mu.Unlock()
			t.Fatal("permit plateau: third acquisition admitted while both engines held")
		}
		var page struct {
			Items []map[string]any `json:"items"`
		}
		f.read("tasks", "list_queue", map[string]any{"all_projects": true, "task_id": thirdID}, &page)
		if len(page.Items) != 1 || page.Items[0]["state"] != "queued" {
			t.Fatal("permit plateau: third acquisition admitted while both engines held")
		}
		if grants != 2 || active != 2 {
			t.Fatal("plateau instrument: held acquisition controls disappeared")
		}
		return pollBlocked() && heartbeatCount() >= beforeHeartbeats+2
	})
	close(first.Release)
	concurrencyWait(t, first.Exited, "plateau release: first process did not exit")
	concurrencyAcknowledge(t, f, concurrencyWait(t, f.bridge.committed, "plateau release: first terminal commit missing"))
	third := concurrencyWait(t, engine.ready, "permit plateau: third engine not admitted after release")
	if third.Binding.TaskID != thirdID || !concurrencyAlive(second.PIDs[0]) || !concurrencyAlive(third.PIDs[0]) {
		t.Fatal("plateau release: surviving and successor controls missing")
	}
	f.bridge.mu.Lock()
	grants := len(f.bridge.grants)
	f.bridge.mu.Unlock()
	engine.mu.Lock()
	active, peak := engine.active, engine.peak
	engine.mu.Unlock()
	if grants != 3 || active != 2 || peak != 2 {
		t.Fatalf("permit plateau: peak concurrency exceeded two: grants=%d active=%d peak=%d", grants, active, peak)
	}
	close(second.Release)
	close(third.Release)
	for range 2 {
		concurrencyAcknowledge(t, f, concurrencyWait(t, f.bridge.committed, "plateau completion: terminal commit missing"))
	}
	concurrencyEventually(t, "plateau completion: three tasks did not settle", func() bool {
		return f.task(first.Binding.TaskID).Status == "completed" && f.task(second.Binding.TaskID).Status == "completed" && f.task(thirdID).Status == "completed"
	})
	stop()
	engine.mu.Lock()
	defer engine.mu.Unlock()
	if engine.active != 0 || engine.peak != 2 {
		t.Fatalf("permit plateau: joined engine ledger mismatch: active=%d peak=%d", engine.active, engine.peak)
	}
}

// The poll loop cannot issue LeaseTask at capacity: observe its next permit wait.
func concurrencyPermitWaitProbe(t *testing.T) func() bool {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("plateau instrument: source location unavailable")
	}
	loopPath := filepath.Join(filepath.Dir(file), "..", "..", "..", "core", "worker", "loop.go")
	data, err := os.ReadFile(loopPath) // #nosec G703 -- inspect this test build's worker source to locate its existing permit wait.
	if err != nil {
		t.Fatal(err)
	}
	boundary := "\t\tselect {\n\t\tcase w.sem <- struct{}{}:"
	if strings.Count(string(data), boundary) != 1 {
		t.Fatal("plateau instrument: worker permit wait source is ambiguous")
	}
	line := strings.Count(string(data[:strings.Index(string(data), boundary)]), "\n") + 1
	location := "/core/worker/loop.go:" + strconv.Itoa(line) + " "
	return func() bool {
		buffer := make([]byte, 1<<20)
		n := runtime.Stack(buffer, true)
		if n == len(buffer) {
			t.Fatal("plateau instrument: goroutine snapshot truncated")
		}
		frames := strings.Split(string(buffer[:n]), "\n")
		for i, frame := range frames {
			if strings.Contains(frame, "worker.(*WorkerLoop).Run(") && i+1 < len(frames) && strings.Contains(frames[i+1], location) {
				return true
			}
		}
		return false
	}
}
