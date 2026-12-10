package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
)

type hardeningCall struct {
	ID           uint64
	Method       string
	Args         []json.RawMessage
	Binding      *executor.LeaseBinding
	Deadline     time.Time
	Cancel       bool
	Hold         bool
	Release      bool
	Controlled   bool
	CancelReason string
	Cause        *hardeningError
	Scope        *execproc.ProcessCensusScope
	ProcessDrain *executor.DrainEvidence
}
type hardeningReply struct {
	ID           uint64
	Values       []json.RawMessage
	Error        *hardeningError
	Prepared     bool
	PrivateToken string
	PrivateStage *executor.StageExecution
}
type hardeningError struct {
	Kind            string
	Handle          uint64
	Shape           string
	Binding         executor.LeaseBinding
	Category, Phase string
	Loss            executor.LeaseLoss
	Children        []*hardeningError
	Protocol        *transport.ProtocolError
}

var hardeningSentinels = map[string]error{
	"canceled": context.Canceled, "deadline": context.DeadlineExceeded,
	"no_tasks": executor.ErrNoTasks, "not_registered": executor.ErrNotRegistered,
	"unhealthy": executor.ErrUnhealthy, "expired": executor.ErrLeaseExpired,
	"not_found": executor.ErrLeaseNotFound, "lost": executor.ErrLeaseLost,
	"invalid_run": executor.ErrInvalidRunBinding,
}

type hardeningOpaqueError struct {
	handle   uint64
	children []error
}

func (e *hardeningOpaqueError) Error() string   { return "opaque host adapter cause" }
func (e *hardeningOpaqueError) Unwrap() []error { return e.children }
func hardeningRestoreError(e *hardeningError) error {
	if e == nil {
		return nil
	}
	if sentinel := hardeningSentinels[e.Kind]; sentinel != nil {
		return sentinel
	}
	children := []error{}
	for _, child := range e.Children {
		children = append(children, hardeningRestoreError(child))
	}
	var cause error
	if len(children) == 1 {
		cause = children[0]
	} else if len(children) > 1 {
		cause = errors.Join(children...)
	}
	switch e.Kind {
	case "transient":
		return &executor.RenewalTransientError{Binding: e.Binding, Category: e.Category, Phase: e.Phase, Err: cause}
	case "loss":
		return &executor.LeaseLostError{Loss: e.Loss, Err: cause}
	case "opaque":
		if e.Protocol != nil {
			return e.Protocol
		}
		if e.Shape == "single" {
			return &hardeningSingleError{handle: e.Handle, cause: cause}
		}
		if e.Shape == "join" {
			return &hardeningOpaqueError{handle: e.Handle, children: children}
		}
		return &hardeningLeafError{handle: e.Handle}
	default:
		return fmt.Errorf("unknown adapter error kind %q", e.Kind)
	}
}

type hardeningClient struct {
	cost            func(string, time.Duration)
	controlled      bool
	mu              sync.Mutex
	writeMu         sync.Mutex
	writer          *transport.Writer
	input           io.WriteCloser
	pending         map[uint64]chan hardeningReply
	next            uint64
	readDone        chan struct{}
	cmd             *exec.Cmd
	policy          executor.ProcessDrainPolicy
	failure         error
	renewalHook     func(LeaseRenewal, error)
	renewalBefore   func()
	completeBefore  func()
	completeHook    func(error)
	registerHook    func(context.Context) error
	heartbeatBefore func()
	heartbeatHook   func(error)
	leaseGate       <-chan struct{}
	leaseHook       func(*executor.TaskLease, error)
	holdNext        atomic.Bool
	prepared        chan hardeningReply
}

// Each client retains its own adapter and provider. Only shutdown is batched:
// ordinary per-client cleanup closes stdin after that worker's cleanup, then
// the final cohort cleanup joins every child and checks the original receipts.
// Baseline mode retains the original serial close-and-wait for cost comparison.
type hardeningClientJoins struct{ wait []func() }

func newHardeningClientJoins(t *testing.T) *hardeningClientJoins {
	t.Helper()
	joins := &hardeningClientJoins{}
	t.Cleanup(func() {
		finish := hardeningCorePhase(t, "teardown")
		defer finish()
		for _, wait := range joins.wait {
			wait()
		}
	})
	return joins
}

func hardeningCorePhase(t *testing.T, phase string) func() {
	t.Helper()
	began := time.Now()
	return func() {
		t.Logf("cost_phase test=%q phase=%s wall_seconds=%.6f", t.Name(), phase, time.Since(began).Seconds())
	}
}

func newHardeningClient(t *testing.T, joins ...*hardeningClientJoins) *hardeningClient {
	t.Helper()
	defer hardeningCorePhase(t, "native-host-start")()
	if os.Getenv("GO_WEFT_TEST_ISOLATED") != "1" || os.Getenv("GO_WORKER_HARDENING_ADAPTER_BINARY") == "" {
		t.Fatal("missing isolated adapter bootstrap")
	}
	//nolint:gosec // G702: parent builds and race-verifies this private test binary; fixed argv, no shell.
	cmd := exec.Command(os.Getenv("GO_WORKER_HARDENING_ADAPTER_BINARY"), "-test.run=^TestWorkerHardeningDecodedAdapterFixture$", "-test.count=1")
	cmd.Env = append(os.Environ(), "GO_WORKER_HARDENING_ADAPTER=1")
	cmd.Stderr = os.Stderr
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	c := &hardeningClient{cost: func(phase string, elapsed time.Duration) {
		t.Logf("cost_phase test=%q phase=%s wall_seconds=%.6f", t.Name(), phase, elapsed.Seconds())
	}, writer: transport.NewWriter(input), input: input, pending: make(map[uint64]chan hardeningReply), readDone: make(chan struct{}), cmd: cmd, prepared: make(chan hardeningReply, 8)}
	go func() {
		defer func() {
			c.mu.Lock()
			if c.failure == nil {
				c.failure = io.EOF
			}
			for _, ch := range c.pending {
				close(ch)
			}
			c.pending = make(map[uint64]chan hardeningReply)
			c.mu.Unlock()
			close(c.readDone)
		}()
		reader := transport.NewReader(output)
		for {
			raw, err := reader.ReadFrame()
			if err != nil {
				c.mu.Lock()
				c.failure = err
				for _, ch := range c.pending {
					close(ch)
				}
				c.pending = make(map[uint64]chan hardeningReply)
				c.mu.Unlock()
				return
			}
			var reply hardeningReply
			if err := json.Unmarshal(raw, &reply); err != nil {
				c.mu.Lock()
				c.failure = err
				c.mu.Unlock()
				return
			}
			if reply.Prepared {
				c.prepared <- reply
				continue
			}
			c.mu.Lock()
			ch := c.pending[reply.ID]
			delete(c.pending, reply.ID)
			c.mu.Unlock()
			if ch == nil {
				continue
			}
			ch <- reply
			close(ch)
		}
	}()
	wait := func() {
		defer hardeningCorePhase(t, "adapter-teardown")()
		select {
		case <-c.readDone:
		case <-time.After(15 * time.Second):
			t.Error("adapter did not join its calls")
			_ = cmd.Process.Kill()
			<-c.readDone
		}
		if err := cmd.Wait(); err != nil {
			t.Errorf("adapter exit: %v", err)
		}
	}
	if len(joins) != 0 && os.Getenv("GO_WORKER_HARDENING_COST_BASELINE") != "1" {
		joins[0].wait = append(joins[0].wait, wait)
		t.Cleanup(func() { _ = input.Close() }) // The cohort joins after all owned clients have closed.
	} else {
		t.Cleanup(func() { _ = input.Close(); wait() })
	}

	var names []string
	if err := c.call(t.Context(), "Inventory", nil, &names); err != nil {
		t.Fatal(err)
	}
	actual := []string{}
	typ := reflect.TypeOf(c)
	for i := 0; i < typ.NumMethod(); i++ {
		actual = append(actual, typ.Method(i).Name)
	}
	slices.Sort(actual)
	slices.Sort(names)
	if !slices.Equal(actual, names) {
		t.Fatalf("backend/proxy optional method parity: proxy=%v backend=%v", actual, names)
	}
	if err := c.call(t.Context(), "ProcessDrainPolicy", nil, &c.policy); err != nil {
		t.Fatal(err)
	}

	var value *executor.TaskLease
	if err := c.call(t.Context(), "ProjectionValue", nil, &value); err != nil || value == nil || value.TaskToken != "control-private-token" || value.StageExecution == nil || value.StageExecution.Engine != "control-engine" {
		t.Fatal("decoded core value projection lost private fields")
	}
	for name, sentinel := range hardeningSentinels {
		err := c.call(t.Context(), "ProjectionError", []any{name}, nil)
		if !errors.Is(err, sentinel) || !errors.Is(err, context.Canceled) {
			t.Fatalf("sentinel projection %s failed", name)
		}
		if name != "lost" && errors.Is(err, executor.ErrLeaseLost) {
			t.Fatal("projection invented lease loss")
		}
	}
	err = c.call(t.Context(), "ProjectionError", []any{"transient"}, nil)
	var transient *executor.RenewalTransientError
	if !errors.As(err, &transient) || !executor.IsRenewalTransient(err, transient.Binding) || errors.Is(err, executor.ErrLeaseLost) {
		t.Fatal("transient projection changed classification")
	}
	err = c.call(t.Context(), "ProjectionError", []any{"terminal"}, nil)
	hardeningAssertTerminalProjection(t, err)
	hardeningCancellationControls(t, c)
	if _, ok := any(c).(executor.WorkspaceRenewalRecorder); ok {
		t.Fatal("proxy invented workspace recorder")
	}
	return c
}
func (c *hardeningClient) call(ctx context.Context, method string, args []any, out any) error {
	call := hardeningCall{Method: method, Controlled: c.controlled}
	if method == "ReportLeaseLoss" {
		drain := executor.ProcessDrainEvidenceFromContext(ctx)
		call.ProcessDrain = &drain
	}
	if method == "RenewLease" {
		call.Hold = c.holdNext.Swap(false)
	}
	for _, arg := range args {
		raw, err := json.Marshal(arg)
		if err != nil {
			return err
		}
		call.Args = append(call.Args, raw)
	}
	if scope, ok := execproc.CensusScopeFromContext(ctx); ok {
		call.Scope = &scope
	}
	if binding, ok := executor.LeaseBindingFromContext(ctx); ok {
		call.Binding = &binding
	}
	if deadline, ok := ctx.Deadline(); ok {
		call.Deadline = deadline
	}
	ch := make(chan hardeningReply, 1)
	c.mu.Lock()
	if c.failure != nil {
		err := c.failure
		c.mu.Unlock()
		return err
	}
	c.next++
	call.ID = c.next
	c.pending[call.ID] = ch
	c.mu.Unlock()
	c.writeMu.Lock()
	err := c.writer.WriteFrame(call)
	c.writeMu.Unlock()
	if err != nil {
		return err
	}
	select {
	case reply, ok := <-ch:
		if !ok {
			return errors.New("adapter closed before receipt")
		}
		if reply.ID != call.ID {
			return errors.New("adapter receipt identity mismatch")
		}
		if reply.Error != nil {
			return hardeningRestoreError(reply.Error)
		}
		if out != nil {
			if len(reply.Values) != 1 {
				return errors.New("adapter value arity mismatch")
			}
			if err := json.Unmarshal(reply.Values[0], out); err != nil {
				return err
			}
			if lease, ok := out.(**executor.TaskLease); ok && *lease != nil {
				(*lease).TaskToken = reply.PrivateToken
				(*lease).StageExecution = reply.PrivateStage
			}
			return nil
		}
		if len(reply.Values) != 0 {
			return errors.New("adapter unexpected value")
		}
		return nil
	case <-ctx.Done():
		c.writeMu.Lock()
		reason := "canceled"
		if errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
			reason = "deadline"
		}
		_ = c.writer.WriteFrame(hardeningCall{ID: call.ID, Cancel: true, CancelReason: reason, Cause: hardeningEncodeCause(context.Cause(ctx))})
		c.writeMu.Unlock()
		return context.Cause(ctx)
	}
}
func (c *hardeningClient) Register(ctx context.Context, identity WorkerIdentity) (RegisterResponse, error) {
	var out RegisterResponse
	began := time.Now()
	err := c.call(ctx, "Register", []any{identity}, &out)
	if c.cost != nil {
		c.cost("registrations", time.Since(began))
	}
	if err == nil && out.Accepted && c.registerHook != nil {
		err = c.registerHook(ctx)
	}
	return out, err
}
func (c *hardeningClient) Heartbeat(ctx context.Context) (HeartbeatResponse, error) {
	if c.heartbeatBefore != nil {
		c.heartbeatBefore()
	}
	var out HeartbeatResponse
	err := c.call(ctx, "Heartbeat", []any{}, &out)
	if c.heartbeatHook != nil {
		c.heartbeatHook(err)
	}
	return out, err
}
func (c *hardeningClient) LeaseTask(ctx context.Context) (*executor.TaskLease, error) {
	if c.leaseGate != nil {
		select {
		case <-c.leaseGate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	var out *executor.TaskLease
	err := c.call(ctx, "LeaseTask", []any{}, &out)
	if c.leaseHook != nil {
		c.leaseHook(out, err)
	}
	return out, err
}
func (c *hardeningClient) AckTask(ctx context.Context, token string) error {
	return c.call(ctx, "AckTask", []any{token}, nil)
}
func (c *hardeningClient) EnterWorkflowState(ctx context.Context, token, from, state string) error {
	return c.call(ctx, "EnterWorkflowState", []any{token, from, state}, nil)
}
func (c *hardeningClient) Progress(ctx context.Context, token string, percentage int, message string) error {
	return c.call(ctx, "Progress", []any{token, percentage, message}, nil)
}
func (c *hardeningClient) ReportOutput(ctx context.Context, token, output string) error {
	return c.call(ctx, "ReportOutput", []any{token, output}, nil)
}
func (c *hardeningClient) Complete(ctx context.Context, token string, result executor.RunResult) error {
	if c.completeBefore != nil {
		c.completeBefore()
	}
	err := c.call(ctx, "Complete", []any{token, result}, nil)
	if c.completeHook != nil {
		c.completeHook(err)
	}
	return err
}
func (c *hardeningClient) Fail(ctx context.Context, token, reason string) error {
	return c.call(ctx, "Fail", []any{token, reason}, nil)
}
func (c *hardeningClient) Escalate(ctx context.Context, token string, event executor.EscalationEvent) error {
	return c.call(ctx, "Escalate", []any{token, event}, nil)
}
func (c *hardeningClient) RecordGateEvaluation(ctx context.Context, record executor.GateEvaluationRecord) error {
	return c.call(ctx, "RecordGateEvaluation", []any{record}, nil)
}
func (c *hardeningClient) ReportLeaseLoss(ctx context.Context, loss executor.LeaseLoss) error {
	return c.call(ctx, "ReportLeaseLoss", []any{loss}, nil)
}
func (c *hardeningClient) ResolveRunBinding(ctx context.Context, binding executor.LeaseBinding) (executor.RunBinding, error) {
	var out executor.RunBinding
	err := c.call(ctx, "ResolveRunBinding", []any{binding}, &out)
	return out, err
}
func (c *hardeningClient) RenewLease(ctx context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
	if c.renewalBefore != nil {
		c.renewalBefore()
	}
	var out LeaseRenewal
	err := c.call(ctx, "RenewLease", []any{ref}, &out)
	if c.renewalHook != nil {
		c.renewalHook(out, err)
	}
	return out, err
}
func (c *hardeningClient) DeclineLease(ctx context.Context, ref executor.LeaseRef) error {
	return c.call(ctx, "DeclineLease", []any{ref}, nil)
}
func (c *hardeningClient) HoldWorkspaceRecovery(ctx context.Context, ref executor.LeaseRef, reason, locator string) error {
	return c.call(ctx, "HoldWorkspaceRecovery", []any{ref, reason, locator}, nil)
}
func (c *hardeningClient) FailWithDrain(ctx context.Context, token, reason string, drain executor.DrainEvidence) error {
	return c.call(ctx, "FailWithDrain", []any{token, reason, drain}, nil)
}
func (c *hardeningClient) EscalateWithDrain(ctx context.Context, token string, event executor.EscalationEvent, drain executor.DrainEvidence) error {
	return c.call(ctx, "EscalateWithDrain", []any{token, event, drain}, nil)
}
func (c *hardeningClient) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return c.call(ctx, "Close", nil, nil)
}
func (c *hardeningClient) ProcessDrainPolicy() executor.ProcessDrainPolicy { return c.policy }
func (c *hardeningClient) ObserveProcessSettlement(ctx context.Context, binding executor.LeaseBinding, drain executor.DrainEvidence) {
	if err := c.call(ctx, "ObserveProcessSettlement", []any{binding, drain}, nil); err != nil {
		c.mu.Lock()
		c.failure = err
		c.mu.Unlock()
	}
}

func (c *hardeningClient) releasePublication(id uint64) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.writer.WriteFrame(hardeningCall{ID: id, Release: true})
}

// The native probe remains in the host module. The core collector receives
// actual kernel observations, never a manufactured drain acknowledgment.
type hardeningProcessProbe struct{ client *hardeningClient }

func (p hardeningProcessProbe) Capture(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
	var out execproc.ProcessIdentity
	err := p.client.call(ctx, "ProbeCapture", []any{pid}, &out)
	return out, err
}
func (p hardeningProcessProbe) Census(ctx context.Context) ([]execproc.ProcessIdentity, error) {
	var out []execproc.ProcessIdentity
	err := p.client.call(ctx, "ProbeCensus", nil, &out)
	return out, err
}
func (p hardeningProcessProbe) SignalOwned(ctx context.Context, id execproc.ProcessIdentity) error {
	return p.client.call(ctx, "ProbeSignal", []any{id}, nil)
}

type hardeningSingleError struct {
	handle uint64
	cause  error
}

func (e *hardeningSingleError) Error() string { return "opaque host adapter wrapper" }
func (e *hardeningSingleError) Unwrap() error { return e.cause }

type hardeningLeafError struct{ handle uint64 }

func (e *hardeningLeafError) Error() string { return "opaque host adapter leaf" }

func (p hardeningProcessProbe) Absent(ctx context.Context, id execproc.ProcessIdentity) (bool, error) {
	var out bool
	err := p.client.call(ctx, "ProbeAbsent", []any{id}, &out)
	return out, err
}

func hardeningEncodeCause(err error) *hardeningError {
	if err == nil {
		return nil
	}
	for name, sentinel := range hardeningSentinels {
		if err == sentinel {
			return &hardeningError{Kind: name}
		}
	}
	out := &hardeningError{Kind: "opaque"}
	switch e := err.(type) {
	case *executor.LeaseLostError:
		out.Kind = "loss"
		out.Loss = e.Loss
	case *executor.RenewalTransientError:
		out.Kind = "transient"
		out.Binding = e.Binding
		out.Category = e.Category
		out.Phase = e.Phase
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		out.Shape = "join"
		for _, child := range joined.Unwrap() {
			out.Children = append(out.Children, hardeningEncodeCause(child))
		}
	} else if child := errors.Unwrap(err); child != nil {
		out.Shape = "single"
		out.Children = []*hardeningError{hardeningEncodeCause(child)}
	}
	return out
}
func hardeningCancellationControls(t *testing.T, c *hardeningClient) {
	t.Helper()
	loss := &executor.LeaseLostError{Loss: executor.LeaseLoss{ExecutionID: "control-execution", TaskID: "control-task", Lease: executor.LeaseRef{Token: "control-token", Generation: "control-generation"}, Reason: executor.LeaseLossExpired}}
	for _, cause := range []error{context.DeadlineExceeded, loss} {
		ch := make(chan hardeningReply, 1)
		c.mu.Lock()
		c.next++
		id := c.next
		c.pending[id] = ch
		c.mu.Unlock()
		c.writeMu.Lock()
		err := c.writer.WriteFrame(hardeningCall{ID: id, Method: "AwaitCancellation", Controlled: true})
		c.writeMu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		prepared := hardeningCoreAwait(t, c.prepared)
		if prepared.ID != id {
			t.Fatal("cancellation entry identity mismatch")
		}
		c.writeMu.Lock()
		err = c.writer.WriteFrame(hardeningCall{ID: id, Cancel: true, Cause: hardeningEncodeCause(cause)})
		c.writeMu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		reply := hardeningCoreAwait(t, ch)
		if reply.ID != id {
			t.Fatal("cancellation receipt identity mismatch")
		}
		restored := hardeningRestoreError(reply.Error)
		if !errors.Is(restored, cause) && cause == context.DeadlineExceeded {
			t.Fatal("deadline cancellation cause lost")
		}
		var got *executor.LeaseLostError
		if cause == loss && (!errors.As(restored, &got) || !hardeningSameLeaseLoss(got.Loss, loss.Loss) || !errors.Is(restored, context.Canceled)) {
			t.Fatal("typed cancellation cause lost")
		}
		if cause == context.DeadlineExceeded && errors.Is(restored, executor.ErrLeaseLost) {
			t.Fatal("deadline cancellation invented authority loss")
		}
	}
}

// hardeningSameLeaseLoss compares a loss field by field: ObservedAt is an
// instant, so struct equality would compare monotonic readings and Location.
func hardeningSameLeaseLoss(a, b executor.LeaseLoss) bool {
	return a.ExecutionID == b.ExecutionID && a.TaskID == b.TaskID &&
		a.Lease.Token == b.Lease.Token && a.Lease.Generation == b.Lease.Generation &&
		a.Reason == b.Reason && a.ObservedAt.Equal(b.ObservedAt)
}

func hardeningCoreBootstrap(t *testing.T) {
	t.Helper()
	temporary := os.TempDir()
	canonical, err := filepath.EvalSymlinks(temporary)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"HOME", "WEFT_RUNTIME_DIR", "WEFT_BUNDLED_PLUGIN_CACHE", "WEFT_PROJECT_ROOT"} {
		path := os.Getenv(key)
		inside := false
		for _, base := range []string{temporary, canonical} {
			relative, err := filepath.Rel(base, path)
			if err == nil && relative != "." && filepath.IsLocal(relative) {
				inside = true
			}
		}
		if !inside {
			t.Fatalf("%s is not a private temporary bootstrap path", key)
		}
		info, err := hardeningStat(filepath.Clean(path))
		if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
			t.Fatalf("%s must be a private directory with mode 0700", key)
		}
	}
	if os.Getenv("GO_WEFT_TEST_ISOLATED") != "1" || os.Getenv("WEFT_HOME") != filepath.Join(os.Getenv("HOME"), ".weft") {
		t.Fatal("invalid isolated home bootstrap")
	}
}

// The parent supplies validated private fixture paths. Anchor each operation to
// its parent directory so the access cannot escape through a raced final link.
func hardeningReadFile(path string) ([]byte, error) {
	path = filepath.Clean(path)
	files, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer func() { _ = files.Close() }() // Content/result errors are authoritative; root close is cleanup only.
	return files.ReadFile(filepath.Base(path))
}

func hardeningWriteFile(path string, data []byte, mode os.FileMode) error {
	path = filepath.Clean(path)
	files, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { _ = files.Close() }() // Preserve the write result; root close is cleanup only.
	return files.WriteFile(filepath.Base(path), data, mode)
}

func hardeningStat(path string) (os.FileInfo, error) {
	path = filepath.Clean(path)
	files, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer func() { _ = files.Close() }() // Preserve the stat result; root close is cleanup only.
	return files.Stat(filepath.Base(path))
}

func hardeningRename(oldPath, newPath string) error {
	oldPath, newPath = filepath.Clean(oldPath), filepath.Clean(newPath)
	if filepath.Dir(oldPath) != filepath.Dir(newPath) {
		return errors.New("clock publication must stay within its private directory")
	}
	files, err := os.OpenRoot(filepath.Dir(oldPath))
	if err != nil {
		return err
	}
	defer func() { _ = files.Close() }() // Preserve the atomic publication result.
	return files.Rename(filepath.Base(oldPath), filepath.Base(newPath))
}
func hardeningRemove(path string) error {
	path = filepath.Clean(path)
	files, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { _ = files.Close() }() // Preserve the marker-removal result.
	return files.Remove(filepath.Base(path))
}

func hardeningAssertTerminalProjection(t *testing.T, err error) {
	t.Helper()
	var protocol *transport.ProtocolError
	if !errors.As(err, &protocol) || protocol.Code != "INVALID_PARAMS" || protocol.ErrorKind() != "completion_refused" || protocol.Details["reason"] != "process_resolution_unavailable" || protocol.Message != "completion control refused" || !errors.Is(err, context.Canceled) || errors.Is(err, executor.ErrLeaseLost) {
		t.Fatalf("terminal projection lost decoded refusal: %v", err)
	}
	if protocol.HasValidatedErrorEvidence() {
		t.Fatal("terminal diagnostic invented provider authority")
	}
}

func TestWorkerHardeningTerminalRestore(t *testing.T) {
	// This is the host's post-decoder test-call DTO, never a provider wire error.
	raw := []byte(`{"Kind":"opaque","Shape":"join","Children":[{"Kind":"opaque","Protocol":{"code":"INVALID_PARAMS","message":"completion control refused","details":{"error_kind":"completion_refused","reason":"process_resolution_unavailable"}}},{"Kind":"canceled"}]}`)
	var reply hardeningError
	if err := json.Unmarshal(raw, &reply); err != nil {
		t.Fatal(err)
	}
	hardeningAssertTerminalProjection(t, hardeningRestoreError(&reply))
}

func TestWorkerHardeningLossDrainProxy(t *testing.T) {
	read, write := io.Pipe()
	defer func() { _ = read.Close(); _ = write.Close() }() // Owned in-memory control transport.
	client := &hardeningClient{writer: transport.NewWriter(write), pending: make(map[uint64]chan hardeningReply)}
	drain := executor.DrainEvidence{State: "proven_drained", Evidence: []execproc.ProcessEvidence{{Nonce: "loss-proxy-launch", NotStarted: true, DrainKnown: true}}}
	loss := executor.LeaseLoss{ExecutionID: "loss-proxy-execution", TaskID: "loss-proxy-task", Lease: executor.LeaseRef{Token: "loss-proxy-token", Generation: "1"}, Reason: executor.LeaseLossExpired}
	done := make(chan error, 1)
	go func() { done <- client.ReportLeaseLoss(executor.WithProcessDrainEvidence(t.Context(), drain), loss) }()
	raw, err := transport.NewReader(read).ReadFrame()
	if err != nil {
		t.Fatal(err)
	}
	var call hardeningCall
	if err := json.Unmarshal(raw, &call); err != nil {
		t.Fatal(err)
	}
	if call.Method != "ReportLeaseLoss" || call.ProcessDrain == nil || !executor.SameDrainEvidence(&drain, call.ProcessDrain) {
		t.Fatal("loss proxy omitted the frozen context drain")
	}
	client.mu.Lock()
	reply := client.pending[call.ID]
	client.mu.Unlock()
	reply <- hardeningReply{ID: call.ID}
	if err := hardeningCoreAwait(t, done); err != nil {
		t.Fatal(err)
	}
}
