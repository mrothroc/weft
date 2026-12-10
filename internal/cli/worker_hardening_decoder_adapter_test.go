//go:build darwin || linux

package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	_ "modernc.org/sqlite"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/procidentity"
)

// These DTOs carry effective core values after the real host backend has
// validated the provider response. They are not provider protocol decoders.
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

type hardeningErrorProjection struct {
	mu       sync.Mutex
	retained map[uint64]error
	next     uint64
}

func (p *hardeningErrorProjection) project(err error) *hardeningError {
	if err == nil {
		return nil
	}
	for name, sentinel := range hardeningSentinels {
		if err == sentinel {
			return &hardeningError{Kind: name}
		}
	}
	out := &hardeningError{}
	switch e := err.(type) {
	case *executor.RenewalTransientError:
		out.Kind, out.Binding, out.Category, out.Phase = "transient", e.Binding, e.Category, e.Phase
	case *executor.LeaseLostError:
		out.Kind, out.Loss = "loss", e.Loss
	default:
		out.Kind = "opaque"
		// This is a diagnostic copy of an already host-decoded refusal. Keep
		// the original retained here; never manufacture private wire evidence.
		if protocol, ok := err.(*transport.ProtocolError); ok {
			out.Protocol = &transport.ProtocolError{Code: protocol.Code, Message: protocol.Message, Details: protocol.Details}
		}
		p.mu.Lock()
		if p.retained == nil {
			p.retained = make(map[uint64]error)
		}
		p.next++
		out.Handle = p.next
		p.retained[out.Handle] = err
		p.mu.Unlock()
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, child := range joined.Unwrap() {
			out.Shape = "join"
			out.Children = append(out.Children, p.project(child))
		}
	} else if child := errors.Unwrap(err); child != nil {
		out.Shape = "single"
		out.Children = []*hardeningError{p.project(child)}
	}
	return out
}

// Invocation is reflective only at this private test-call boundary: methods
// execute on the actual backend, including routeDirect and operation decoders.
func hardeningInvoke(ctx context.Context, backend any, call hardeningCall, projection *hardeningErrorProjection) (reply hardeningReply) {
	reply.ID = call.ID
	if call.ProcessDrain != nil {
		// Carry core evidence as a context value; the real backend alone owns
		// wireProcessDrain and the provider-facing loss report encoding.
		ctx = executor.WithProcessDrainEvidence(ctx, *call.ProcessDrain)
	}
	if call.Method == "AwaitCancellation" {
		<-ctx.Done()
		reply.Error = projection.project(errors.Join(context.Cause(ctx), ctx.Err()))
		return
	}
	if call.Method == "ProjectionValue" {
		if hardeningProjectionValue == nil {
			reply.Error = projection.project(errors.New("value controls not initialized"))
			return
		}
		raw, _ := json.Marshal(hardeningProjectionValue)
		reply.Values = []json.RawMessage{raw}
		reply.PrivateToken = hardeningProjectionValue.TaskToken
		reply.PrivateStage = hardeningProjectionValue.StageExecution
		return
	}
	if call.Method == "ProjectionError" {
		var kind string
		if len(call.Args) != 1 || json.Unmarshal(call.Args[0], &kind) != nil {
			reply.Error = projection.project(errors.New("invalid error control"))
			return
		}
		cause := hardeningSentinels[kind]
		if kind == "terminal" {
			cause = hardeningTerminalControl(ctx, "INVALID_PARAMS")
		}
		if cause == nil {
			cause = &executor.RenewalTransientError{Binding: executor.LeaseBinding{ExecutionID: "control-execution", TaskID: "control-task", Lease: executor.LeaseRef{Token: "control-token", Generation: "control-generation"}}, Category: "store_busy", Phase: "renewal_update"}
		}
		reply.Error = projection.project(fmt.Errorf("control wrapper: %w", errors.Join(cause, context.Canceled)))
		return
	}
	if call.Method == "ProbeCapture" || call.Method == "ProbeCensus" || call.Method == "ProbeSignal" || call.Method == "ProbeAbsent" {
		probe := procidentity.ExecutionProbe{}
		var out any
		var err error
		switch call.Method {
		case "ProbeCapture":
			var pid int
			if len(call.Args) != 1 || json.Unmarshal(call.Args[0], &pid) != nil {
				err = errors.New("invalid probe pid")
			} else {
				out, err = probe.Capture(ctx, pid)
			}
		case "ProbeCensus":
			out, err = probe.Census(ctx)
		case "ProbeAbsent":
			var id execproc.ProcessIdentity
			if len(call.Args) != 1 || json.Unmarshal(call.Args[0], &id) != nil {
				err = errors.New("invalid absence identity")
			} else {
				out, err = probe.Absent(ctx, id)
			}
		case "ProbeSignal":
			var id execproc.ProcessIdentity
			if len(call.Args) != 1 || json.Unmarshal(call.Args[0], &id) != nil {
				err = errors.New("invalid signal identity")
			} else {
				err = probe.SignalOwned(ctx, id)
			}
		}
		if err != nil {
			if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
				fmt.Fprintln(os.Stderr, "BLOCKED: native process identity operation refused by OS permissions")
			}
			reply.Error = projection.project(err)
			return
		}
		if out != nil {
			raw, marshalErr := json.Marshal(out)
			if marshalErr != nil {
				reply.Error = projection.project(marshalErr)
				return
			}
			reply.Values = []json.RawMessage{raw}
		}
		return
	}
	if call.Method == "WriterBegin" || call.Method == "WriterEnd" || call.Method == "WriterProbe" {
		ok, err := hardeningWriterOperation(ctx, call.Method)
		if err != nil {
			reply.Error = projection.project(err)
			return
		}
		raw, _ := json.Marshal(ok)
		reply.Values = []json.RawMessage{raw}
		return
	}
	if call.Method == "Inventory" {
		typ := reflect.TypeOf(backend)
		names := []string{}
		for i := 0; i < typ.NumMethod(); i++ {
			names = append(names, typ.Method(i).Name)
		}
		raw, err := json.Marshal(names)
		if err != nil {
			reply.Error = projection.project(err)
			return
		}
		reply.Values = []json.RawMessage{raw}
		return
	}
	method := reflect.ValueOf(backend).MethodByName(call.Method)
	if !method.IsValid() {
		reply.Error = projection.project(errors.New("adapter method absent"))
		return
	}
	typ := method.Type()
	args := []reflect.Value{}
	arg := 0
	contextType := reflect.TypeFor[context.Context]()
	for i := 0; i < typ.NumIn(); i++ {
		if typ.In(i) == contextType {
			args = append(args, reflect.ValueOf(ctx))
			continue
		}
		if arg >= len(call.Args) {
			reply.Error = projection.project(errors.New("adapter argument missing"))
			return
		}
		value := reflect.New(typ.In(i))
		if err := json.Unmarshal(call.Args[arg], value.Interface()); err != nil {
			reply.Error = projection.project(err)
			return
		}
		args = append(args, value.Elem())
		arg++
	}
	if arg != len(call.Args) {
		reply.Error = projection.project(errors.New("adapter argument surplus"))
		return
	}
	for _, value := range method.Call(args) {
		if value.Type() == reflect.TypeFor[error]() {
			if !value.IsNil() {
				err := value.Interface().(error)
				var wire *transport.ProtocolError
				if errors.As(err, &wire) && wire.Code == "INTERNAL" {
					hardeningInternalObserved.Store(true)
					hardeningFirstInternalOnce.Do(func() {
						hardeningFirstInternalMethod = call.Method
						hardeningFirstInternalError = err.Error()
					})
				}
				reply.Error = projection.project(err)
			}
			continue
		}
		if lease, ok := value.Interface().(*executor.TaskLease); ok && lease != nil {
			reply.PrivateToken = lease.TaskToken
			reply.PrivateStage = lease.StageExecution
		}
		raw, err := json.Marshal(value.Interface())
		if err != nil {
			reply.Error = projection.project(err)
			return
		}
		reply.Values = append(reply.Values, raw)
	}
	return
}

func hardeningServeAdapter(ctx context.Context, input io.Reader, output io.Writer, backend any) error {
	reader, writer := transport.NewReader(input), transport.NewWriter(output)
	var writeMu, cancelMu sync.Mutex
	cancels := make(map[uint64]context.CancelCauseFunc)
	releases := make(map[uint64]chan struct{})
	var workers sync.WaitGroup
	defer func() {
		cancelMu.Lock()
		for _, cancel := range cancels {
			cancel(context.Canceled)
		}
		cancelMu.Unlock()
		workers.Wait()
	}()
	projection := &hardeningErrorProjection{}
	for {
		raw, err := reader.ReadFrame()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		var call hardeningCall
		if err := json.Unmarshal(raw, &call); err != nil {
			return err
		}
		cancelMu.Lock()
		if call.Release {
			if gate := releases[call.ID]; gate != nil {
				close(gate)
				delete(releases, call.ID)
			}
			cancelMu.Unlock()
			continue
		}
		if call.Cancel {
			if cancel := cancels[call.ID]; cancel != nil {
				cause := hardeningRestoreCoreCause(call.Cause)
				if cause == nil {
					cause = hardeningSentinels[call.CancelReason]
				}
				if cause == nil {
					cause = context.Canceled
				}
				cancel(cause)
			}
			cancelMu.Unlock()
			continue
		}
		if _, exists := cancels[call.ID]; exists || call.ID == 0 {
			cancelMu.Unlock()
			return errors.New("adapter duplicate call")
		}
		requestCtx, cancelCause := context.WithCancelCause(ctx)
		cancel := func() { cancelCause(context.Canceled) }
		if !call.Controlled && !call.Deadline.IsZero() {
			deadlineCtx, deadlineCancel := context.WithDeadline(requestCtx, call.Deadline)
			prior := cancel
			cancel = func() { deadlineCancel(); prior() }
			requestCtx = deadlineCtx
		}
		if call.Scope != nil {
			requestCtx = execproc.WithProcessCensusScope(requestCtx, *call.Scope)
		}
		if call.Binding != nil {
			requestCtx = executor.WithLeaseBinding(requestCtx, *call.Binding)
		}
		requestCtx = hardeningCauseContext{requestCtx}
		cancels[call.ID] = cancelCause
		gate := make(chan struct{})
		if call.Hold {
			releases[call.ID] = gate
		}
		cancelMu.Unlock()
		workers.Add(1)
		go func(call hardeningCall, requestCtx context.Context, cancel context.CancelFunc) {
			defer workers.Done()
			defer cancel()
			if call.Method == "AwaitCancellation" {
				writeMu.Lock()
				_ = writer.WriteFrame(hardeningReply{ID: call.ID, Prepared: true})
				writeMu.Unlock()
			}
			reply := hardeningInvoke(requestCtx, backend, call, projection)
			if call.Hold {
				reply.Prepared = true
				writeMu.Lock()
				_ = writer.WriteFrame(reply)
				writeMu.Unlock()
				select {
				case <-gate:
				case <-requestCtx.Done():
				}
				reply.Prepared = false
			}
			writeMu.Lock()
			err := writer.WriteFrame(reply)
			writeMu.Unlock()
			cancelMu.Lock()
			delete(cancels, call.ID)
			cancelMu.Unlock()
			if err != nil {
				cancel()
			}
		}(call, requestCtx, cancel)
	}
}

// This entry has no effects in ordinary package runs. The capstone owns the
// provider binary, project and isolation bootstrap, and joins this process.
func TestWorkerHardeningDecodedAdapterFixture(t *testing.T) {
	if os.Getenv("GO_WORKER_HARDENING_ADAPTER") != "1" {
		t.Skip("private capstone helper")
	}
	if os.Getenv("GO_WEFT_TEST_ISOLATED") != "1" {
		t.Fatal("missing isolated parent")
	}
	hardeningHostBootstrap(t)
	hardeningAdapterConformance(t)
	backend := hardeningNativeBackend(t)
	serveErr := hardeningServeAdapter(t.Context(), os.Stdin, os.Stdout, backend)
	writeHardeningAdapterVerdict(serveErr)
	if serveErr != nil {
		t.Fatalf("decoded adapter failed: %v", serveErr)
	}
	if hardeningInternalObserved.Load() {
		t.Error("native store error escaped as INTERNAL")
	}
}

// writeHardeningAdapterVerdict emits one diagnostic line to stderr when the
// adapter observed a native INTERNAL or a serve error. stderr is not the framed
// protocol stream, and the capstone retains any line containing
// "adapter conformance:" (observations_test.go). Nothing is emitted on a clean
// run. This replaces the temporary JSON receipt; the only information the
// receipt carried that this line does not is its machine-parseable format.
func writeHardeningAdapterVerdict(serveErr error) {
	if !hardeningInternalObserved.Load() && serveErr == nil {
		return
	}
	serve := ""
	if serveErr != nil {
		serve = serveErr.Error()
	}
	fmt.Fprintf(os.Stderr, "adapter conformance: internal_observed=%v method=%q error=%q serve_error=%q pid=%d\n",
		hardeningInternalObserved.Load(), hardeningFirstInternalMethod, hardeningFirstInternalError, serve, os.Getpid())
}

var hardeningProjectionValue *executor.TaskLease
var hardeningInternalObserved atomic.Bool

var (
	hardeningFirstInternalOnce   sync.Once
	hardeningFirstInternalMethod string
	hardeningFirstInternalError  string
)

func hardeningAdapterConformance(t *testing.T) {
	t.Helper()
	hardeningProjectionValue = hardeningLeaseCodecControls(t)
	hardeningProjectionValue.TaskToken = "control-private-token"
	hardeningProjectionValue.StageExecution = &executor.StageExecution{Engine: "control-engine", Model: "control-model"}
	binding := executor.LeaseBinding{ExecutionID: "control-execution", TaskID: "control-task", Lease: executor.LeaseRef{Token: "control-token", Generation: "control-generation"}}
	for _, mutate := range []string{"matching", "token", "generation", "task", "execution", "run"} {
		echo := binding
		switch mutate {
		case "token":
			echo.Lease.Token += "other"
		case "generation":
			echo.Lease.Generation += "other"
		case "task":
			echo.TaskID += "other"
		case "execution":
			echo.ExecutionID += "other"
		case "run":
			echo.Run = executor.RunBinding{RunID: "other-run", Attempt: 1, Placement: "pool", DispatchedAt: time.Now().UTC(), Lease: echo.Lease}
		}
		b := &pluginWorkerBackend{routeFn: func(_ context.Context, _ string, _, _ any) error {
			return hardeningTransientWire(echo)
		}}
		ctx := executor.WithLeaseBinding(t.Context(), binding)
		_, err := b.RenewLease(ctx, binding.Lease)
		if executor.IsRenewalTransient(err, binding) != (mutate == "matching") {
			hardeningConformanceFailure(t, "decoder identity control %s failed", mutate)
		}
		projected := (&hardeningErrorProjection{}).project(err)
		if projected == nil {
			hardeningConformanceFailure(t, "error projection discarded decoder refusal")
		}
	}
	// Check both the presence and absence of optional interfaces on the object
	// actually adapted. The core peer additionally compares its method inventory.
	loss := executor.LeaseLoss{ExecutionID: binding.ExecutionID, TaskID: binding.TaskID, Lease: binding.Lease, Reason: executor.LeaseLossExpired}
	decodedLoss := coreproto.DecodeRenewalError(executor.WithLeaseBinding(t.Context(), binding), coreproto.LeaseLossError(loss))
	if !errors.Is(decodedLoss, executor.ErrLeaseLost) {
		hardeningConformanceFailure(t, "definite loss control failed")
	}
	backend := &pluginWorkerBackend{}
	if _, ok := any(backend).(worker.LeaseDecliner); !ok {
		hardeningConformanceFailure(t, "decliner disappeared")
	}
	if _, ok := any(backend).(executor.WorkspaceRenewalRecorder); ok {
		hardeningConformanceFailure(t, "authority unexpectedly owns workspace recording")
	}
	for name, sentinel := range hardeningSentinels {
		projected := (&hardeningErrorProjection{}).project(errors.Join(sentinel, context.Canceled))
		if len(projected.Children) != 2 || projected.Children[0].Kind != name || projected.Children[1].Kind != "canceled" {
			hardeningConformanceFailure(t, "sentinel projection %s failed", name)
		}
	}
}

// This private control holds an actual SQLite writer, without altering a row.
// It is deliberately outside the provider protocol and the backend method set.
var hardeningWriter struct {
	sync.Mutex
	db          *sql.DB
	conn        *sql.Conn
	timer       *time.Timer
	expired     bool
	expiredDone chan struct{}
	expiryErr   error
}

func hardeningWriterOperation(ctx context.Context, method string) (bool, error) {
	hardeningWriter.Lock()
	defer hardeningWriter.Unlock()
	switch method {
	case "WriterBegin":
		if hardeningWriter.conn != nil {
			return false, errors.New("writer already held")
		}
		db, err := sql.Open("sqlite", filepath.Join(os.Getenv("WEFT_PROJECT_ROOT"), ".weft", "sdlc.db"))
		if err != nil {
			return false, err
		}
		db.SetMaxOpenConns(2)
		conn, err := db.Conn(ctx)
		if err != nil {
			_ = db.Close()
			return false, err
		}
		if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
			_ = conn.Close()
			_ = db.Close()
			return false, err
		}
		hardeningWriter.db, hardeningWriter.conn = db, conn
		hardeningWriter.expired = false
		hardeningWriter.expiryErr = nil
		hardeningWriter.expiredDone = make(chan struct{})
		hardeningWriter.timer = nil
		// The RPC's completion cancels its request context. Only the absolute
		// cutoff governs this independent resource watchdog, never ctx.Done().
		if cutoff, ok := ctx.Deadline(); ok {
			hardeningWriter.timer = time.AfterFunc(time.Until(cutoff), func() { hardeningExpireWriter(conn) })
		}
		return true, nil
	case "WriterEnd":
		if hardeningWriter.conn == nil {
			if hardeningWriter.expired {
				return false, errors.Join(errHardeningWriterBudget, hardeningWriter.expiryErr)
			}
			return false, errors.New("writer not held")
		}
		if hardeningWriter.timer != nil {
			hardeningWriter.timer.Stop()
		}
		return true, hardeningReleaseWriterLocked(ctx)
	case "WriterProbe":
		if hardeningWriter.db == nil {
			return false, errors.New("writer not held")
		}
		conn, err := hardeningWriter.db.Conn(ctx)
		if err != nil {
			return false, err
		}
		defer func() { _ = conn.Close() }() // Best-effort cleanup; operation results are checked separately.
		if _, err := conn.ExecContext(ctx, "PRAGMA busy_timeout=0"); err != nil {
			return false, err
		}
		_, err = conn.ExecContext(ctx, "BEGIN IMMEDIATE")
		if err == nil {
			_, _ = conn.ExecContext(ctx, "ROLLBACK")
			return false, errors.New("competing writer unexpectedly admitted")
		}
		var coded interface{ Code() int }
		if !errors.As(err, &coded) || coded.Code()&255 != 5 {
			return false, err
		}
		return true, nil
	}
	return false, errors.New("unknown private writer operation")
}

var errHardeningWriterBudget = errors.New("test writer exceeded confirmed-deadline budget")

// Caller owns hardeningWriter.Mutex. The rollback releases the actual SQLite
// writer even if the coordinator is stuck awaiting a held publication.
func hardeningReleaseWriterLocked(ctx context.Context) error {
	_, err := hardeningWriter.conn.ExecContext(ctx, "ROLLBACK")
	closeErr := hardeningWriter.conn.Close()
	dbErr := hardeningWriter.db.Close()
	hardeningWriter.conn = nil
	hardeningWriter.db = nil
	return errors.Join(err, closeErr, dbErr)
}
func hardeningExpireWriter(conn *sql.Conn) {
	hardeningWriter.Lock()
	defer hardeningWriter.Unlock()
	if hardeningWriter.conn != conn {
		return
	} // A late watchdog cannot release a new window.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	hardeningWriter.expiryErr = hardeningReleaseWriterLocked(ctx)
	hardeningWriter.expired = true
	close(hardeningWriter.expiredDone)
}

type hardeningCauseContext struct{ context.Context }

func (c hardeningCauseContext) Err() error {
	if errors.Is(context.Cause(c.Context), context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return c.Context.Err()
}
func hardeningRestoreCoreCause(e *hardeningError) error {
	if e == nil {
		return nil
	}
	if sentinel := hardeningSentinels[e.Kind]; sentinel != nil {
		return sentinel
	}
	children := []error{}
	for _, child := range e.Children {
		children = append(children, hardeningRestoreCoreCause(child))
	}
	var cause error
	if len(children) == 1 {
		cause = children[0]
	} else if len(children) > 1 {
		cause = errors.Join(children...)
	}
	switch e.Kind {
	case "loss":
		return &executor.LeaseLostError{Loss: e.Loss, Err: cause}
	case "transient":
		return &executor.RenewalTransientError{Binding: e.Binding, Category: e.Category, Phase: e.Phase, Err: cause}
	default:
		if e.Shape == "join" {
			return errors.Join(children...)
		}
		if cause != nil {
			return fmt.Errorf("private core cause: %w", cause)
		}
		return errors.New("opaque private core cause")
	}
}

// A conformance refusal occurs before the framed server starts. Mirror only its
// fixed diagnostic to stderr so the framing client cannot swallow the verdict.
func hardeningConformanceFailure(t *testing.T, format string, args ...any) {
	t.Helper()
	fmt.Fprintf(os.Stderr, "ERROR adapter conformance: "+format+"\n", args...)
	t.Fatalf(format, args...)
}

// This ordinary package test uses only a private SQLite file, not native process
// identity or capstone children. The real watchdog is the behavior under test;
// the five-second timer can only report a hang and cannot advance the schedule.
func TestWorkerHardeningWriterWatchdogBudget(t *testing.T) {
	root := t.TempDir()
	t.Setenv("WEFT_PROJECT_ROOT", root)
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(time.Second))
	defer cancel()
	if ok, err := hardeningWriterOperation(ctx, "WriterBegin"); err != nil || !ok {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _, _ = hardeningWriterOperation(context.Background(), "WriterEnd") })
	hardeningWriter.Lock()
	expired := hardeningWriter.expiredDone
	hardeningWriter.Unlock()
	hang := time.NewTimer(5 * time.Second)
	defer hang.Stop()
	select {
	case <-expired:
	case <-hang.C:
		t.Fatal("hang watchdog: bounded SQLite writer was not released")
	}
	if _, err := hardeningWriterOperation(t.Context(), "WriterEnd"); !errors.Is(err, errHardeningWriterBudget) {
		t.Fatalf("expired hold was silently accepted: %v", err)
	}
	db, err := sql.Open("sqlite", filepath.Join(root, ".weft", "sdlc.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }() // Best-effort cleanup; operation results are checked separately.
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(t.Context(), "PRAGMA busy_timeout=0"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatalf("watchdog stranded real writer: %v", err)
	}
	if _, err := db.ExecContext(t.Context(), "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
}
func TestWorkerHardeningWriterWatchdogRelease(t *testing.T) {
	root := t.TempDir()
	t.Setenv("WEFT_PROJECT_ROOT", root)
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(time.Minute))
	defer cancel()
	if ok, err := hardeningWriterOperation(ctx, "WriterBegin"); err != nil || !ok {
		t.Fatalf("begin: %v", err)
	}
	hardeningWriter.Lock()
	old := hardeningWriter.conn
	expired := hardeningWriter.expiredDone
	hardeningWriter.Unlock()
	// A completed RPC cancels its request context, not the resource budget.
	cancel()
	if ok, err := hardeningWriterOperation(t.Context(), "WriterProbe"); err != nil || !ok {
		t.Fatalf("actual BUSY witness: %v", err)
	}
	if ok, err := hardeningWriterOperation(t.Context(), "WriterEnd"); err != nil || !ok {
		t.Fatalf("timely release: %v", err)
	}
	select {
	case <-expired:
		t.Fatal("timely release was marked expired")
	default:
	}
	if ok, err := hardeningWriterOperation(t.Context(), "WriterBegin"); err != nil || !ok {
		t.Fatalf("next begin: %v", err)
	}
	t.Cleanup(func() { _, _ = hardeningWriterOperation(context.Background(), "WriterEnd") })
	hardeningExpireWriter(old)
	if ok, err := hardeningWriterOperation(t.Context(), "WriterProbe"); err != nil || !ok {
		t.Fatalf("late old watchdog released a new writer: %v", err)
	}
	if ok, err := hardeningWriterOperation(t.Context(), "WriterEnd"); err != nil || !ok {
		t.Fatalf("next release: %v", err)
	}
}

// Exercise Complete on the real backend and decode its actual request with the
// production operation codec. This control needs no native identity probe.
func hardeningTerminalControl(ctx context.Context, code string) error {
	ref := executor.LeaseRef{Token: "control-token", Generation: "control-generation"}
	binding := executor.LeaseBinding{TaskID: "control-task", ExecutionID: "control-execution", Lease: ref, Run: executor.RunBinding{RunID: "control-run", Attempt: 1, Placement: "pool", DispatchedAt: time.Now().UTC(), Lease: ref}}
	result := executor.RunResult{Success: true, WorkspaceResultRef: &executor.WorkspaceResultRef{Branch: "refs/heads/control-result"}}
	backend := &pluginWorkerBackend{routeFn: func(ctx context.Context, method string, params, out any) error {
		if method != coreproto.MethodWorkerComplete || out != nil {
			return errors.New("terminal control routed the wrong operation")
		}
		raw, err := marshalPluginWorkerParams(params)
		if err != nil {
			return err
		}
		decoded, err := coreproto.DecodeWorkerCompleteParams(raw)
		if err != nil {
			return err
		}
		if decoded.LeaseToken != ref.Token || decoded.ExecutionID != binding.ExecutionID || !decoded.Run.Equal(binding.Run) || decoded.Result.WorkspaceResultRef == nil || *decoded.Result.WorkspaceResultRef != *result.WorkspaceResultRef || !decoded.Result.Success {
			return errors.New("terminal operation codec lost binding or result evidence")
		}
		_, err = hostproto.DecodeDaemonResponse(method, &transport.Response{Error: &transport.ProtocolError{Code: code, Message: "completion control refused", Details: map[string]any{"error_kind": "completion_refused", "reason": "process_resolution_unavailable"}}})
		return err
	}}
	return backend.Complete(executor.WithLeaseBinding(ctx, binding), ref.Token, result)
}

func TestWorkerHardeningTerminalProjection(t *testing.T) {
	for _, code := range []string{"INVALID_PARAMS", "INTERNAL"} {
		t.Run(code, func(t *testing.T) {
			err := hardeningTerminalControl(t.Context(), code)
			var original *transport.ProtocolError
			if !errors.As(err, &original) || original.Code != code {
				t.Fatalf("production terminal control failed: %v", err)
			}
			projection := &hardeningErrorProjection{}
			projected := projection.project(errors.Join(err, context.Canceled))
			raw, err := json.Marshal(projected)
			if err != nil {
				t.Fatal(err)
			}
			var reply hardeningError
			if err := json.Unmarshal(raw, &reply); err != nil {
				t.Fatal(err)
			}
			if len(reply.Children) != 2 || reply.Children[1].Kind != "canceled" {
				t.Fatal("terminal projection lost error tree")
			}
			leaf := reply.Children[0]
			if leaf.Protocol == nil || leaf.Protocol.Code != original.Code || leaf.Protocol.Message != original.Message || leaf.Protocol.ErrorKind() != original.ErrorKind() || leaf.Protocol.Details["reason"] != "process_resolution_unavailable" {
				t.Fatal("terminal projection hid protocol refusal")
			}
			if leaf.Protocol.HasValidatedErrorEvidence() {
				t.Fatal("diagnostic projection invented authority evidence")
			}
			if projection.retained[leaf.Handle] != original {
				t.Fatal("terminal projection discarded original host error")
			}
		})
	}
}

// hardeningSameLeaseLoss compares a loss field by field: ObservedAt is an
// instant, so struct equality would compare monotonic readings and Location.
func hardeningSameLeaseLoss(a, b executor.LeaseLoss) bool {
	return a.ExecutionID == b.ExecutionID && a.TaskID == b.TaskID &&
		a.Lease.Token == b.Lease.Token && a.Lease.Generation == b.Lease.Generation &&
		a.Reason == b.Reason && a.ObservedAt.Equal(b.ObservedAt)
}

func TestWorkerHardeningLossDrainAdapter(t *testing.T) {
	drain := executor.DrainEvidence{State: "proven_drained", Evidence: []execproc.ProcessEvidence{{Nonce: "loss-adapter-launch", NotStarted: true, DrainKnown: true}}}
	loss := executor.LeaseLoss{ExecutionID: "loss-adapter-execution", TaskID: "loss-adapter-task", Lease: executor.LeaseRef{Token: "loss-adapter-token", Generation: "1"}, Reason: executor.LeaseLossExpired}
	invoked := false
	backend := &pluginWorkerBackend{drainPolicy: executor.ProcessDrainPolicy{HoldsUnknown: true}, routeFn: func(ctx context.Context, method string, params, out any) error {
		invoked = true
		if method != coreproto.MethodWorkerLeaseLost || out != nil {
			return errors.New("loss adapter routed the wrong operation")
		}
		raw, err := marshalPluginWorkerParams(params)
		if err != nil {
			return err
		}
		decoded, err := coreproto.DecodeWorkerLeaseLostParams(raw)
		if err != nil {
			return err
		}
		if !hardeningSameLeaseLoss(decoded.Loss, loss) || decoded.ProcessDrain == nil {
			return errors.New("loss adapter omitted the production drain member")
		}
		actual := executor.DrainEvidence{State: decoded.ProcessDrain.State, Evidence: decoded.ProcessDrain.Evidence, Reason: decoded.ProcessDrain.Reason}
		if !executor.SameDrainEvidence(&drain, &actual) {
			return errors.New("loss adapter altered production drain evidence")
		}
		return nil
	}}
	raw, err := json.Marshal(loss)
	if err != nil {
		t.Fatal(err)
	}
	call := hardeningCall{ID: 1, Method: "ReportLeaseLoss", Args: []json.RawMessage{raw}, ProcessDrain: &drain}
	// Exercise the serialized private boundary, then delegate encoding to the
	// actual backend and validate its request with the production operation codec.
	envelope, err := json.Marshal(call)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(envelope, &call); err != nil {
		t.Fatal(err)
	}
	reply := hardeningInvoke(t.Context(), backend, call, &hardeningErrorProjection{})
	if reply.Error != nil || !invoked {
		t.Fatal("loss adapter failed production context/codec parity")
	}
}
