//go:build darwin || linux

package unifieddispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

type delivery struct {
	Binding        executor.LeaseBinding
	Entry, Retired uint64
	Event          executor.RunEvent
	Receipt        executor.EventReceipt
	Err            error
	Returned       bool
}
type recording struct {
	marker         uint64
	mu             sync.Mutex
	deliveries     []*delivery
	calls          map[string]int
	kinds          map[string][]string
	sealed         bool
	late           int
	audits         chan *auditHold
	pending        map[string]bool
	unacknowledged int
}

func newRecording() *recording {
	return &recording{calls: map[string]int{}, kinds: map[string][]string{}, audits: make(chan *auditHold, 4), pending: map[string]bool{}}
}
func (r *recording) wrap(base executor.EventSink) executor.EventSink { return recordingSink{r, base} }

type recordingSink struct {
	record *recording
	base   executor.EventSink
}

func (s recordingSink) Deliver(ctx context.Context, e executor.RunEvent) (executor.EventReceipt, error) {
	frozen, err := executor.FreezeRunEvent(e)
	if err != nil {
		return executor.EventReceipt{}, err
	}
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok {
		return executor.EventReceipt{}, executor.ErrInvalidRunBinding
	}
	d := &delivery{Event: frozen, Binding: binding}
	s.record.mu.Lock()
	if s.record.sealed {
		s.record.late++
	}
	s.record.marker++
	d.Entry = s.record.marker
	s.record.deliveries = append(s.record.deliveries, d)
	s.record.mu.Unlock()
	receipt, err := s.base.Deliver(ctx, e)
	s.record.mu.Lock()
	d.Receipt = receipt
	d.Err = err
	d.Returned = true
	s.record.marker++
	d.Retired = s.record.marker
	s.record.mu.Unlock()
	return receipt, err
}
func (r *recording) terminal(token, kind string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls[token]++
	r.kinds[token] = append(r.kinds[token], kind)
}

type recordingWorker struct {
	*e2eutil.NativeWorker
	record *recording
}

func (b *recordingWorker) Complete(ctx context.Context, token string, result executor.RunResult) error {
	b.record.beforeEffect(ctx)
	b.record.terminal(token, "complete")
	return b.NativeWorker.Complete(ctx, token, result)
}
func (b *recordingWorker) Fail(ctx context.Context, token, reason string) error {
	b.record.terminal(token, "fail")
	return b.NativeWorker.Fail(ctx, token, reason)
}
func (b *recordingWorker) Escalate(ctx context.Context, token string, e executor.EscalationEvent) error {
	b.record.terminal(token, "escalate")
	return b.NativeWorker.Escalate(ctx, token, e)
}

// pendingRunDeliveries includes workers not yet inside the recorder. In particular,
// counting active Deliver calls alone misses deliverFrozen's scheduled child.
// These source-owned frame names are pinned by the positive retirement control.
func pendingRunDeliveries() string {
	size := 64 * 1024
	var stack []byte
	for {
		stack = make([]byte, size)
		n := runtime.Stack(stack, true)
		if n < len(stack) {
			stack = stack[:n]
			break
		}
		size *= 2
	}
	var pending []string
	for _, goroutine := range strings.Split(string(stack), "\n\n") {
		for _, marker := range []string{"executor.(*RunEventSession).deliverFrozen", "executor.StartOutputFlushLoop", "worker.(*renewalEventPump).run", "worker.(*RunOnceExecutor).RunOnce", "worker.(*WorkerLoop).Run.func", "worker.(*WorkerLoop).pollLoop.func"} {
			if strings.Contains(goroutine, marker) {
				pending = append(pending, goroutine)
				break
			}
		}
	}
	return strings.Join(pending, "\n\n")
}
func (r *recording) seal(t *testing.T) {
	t.Helper()
	e2eutil.WorkerConcurrencyWait(t, "native event workers did not retire", func() bool {
		if pendingRunDeliveries() != "" {
			return false
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		for _, d := range r.deliveries {
			if !d.Returned {
				return false
			}
		}
		return true
	})
	r.mu.Lock()
	r.sealed = true
	r.mu.Unlock()
	t.Cleanup(func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.late != 0 {
			t.Errorf("sink deliveries after seal=%d", r.late)
		}
	})
}
func (r *recording) assert(t *testing.T, runs int) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.sealed || r.late != 0 {
		t.Fatalf("unsealed/late full capture: %v/%d", r.sealed, r.late)
	}
	streams := map[string][]*delivery{}
	for _, d := range r.deliveries {
		streams[d.Event.RunID] = append(streams[d.Event.RunID], d)
	}
	if len(streams) != runs || len(r.calls) != runs {
		t.Fatalf("capture runs=%d Complete-call leases=%d want=%d", len(streams), len(r.calls), runs)
	}
	for token, n := range r.calls {
		if n != 1 || len(r.kinds[token]) != 1 || r.kinds[token][0] != "complete" {
			t.Errorf("attempted terminal submissions for one acquisition=%d want 1", n)
		}
	}
	for run, stream := range streams {
		counts := map[string]int{}
		var prior uint64
		ids := map[string]bool{}
		signature := []string{}
		for _, d := range stream {
			e := d.Event
			if e.RunID != d.Binding.Run.RunID || e.Attempt != d.Binding.Run.Attempt || e.LeaseGeneration != d.Binding.Lease.Generation {
				t.Errorf("event acquisition correlation mismatch")
			}
			if err := e.Validate(); err != nil {
				t.Fatal(err)
			}
			if ids[e.EventID] {
				t.Errorf("duplicate envelope attempt %s", e.EventID)
			}
			ids[e.EventID] = true
			if !d.Returned || d.Entry >= d.Retired {
				t.Fatal("diagnostic reached capture after its retirement point")
			}
			if e.Durability == "required" {
				if e.Sequence <= prior {
					t.Errorf("required receive order run=%s sequence=%d after=%d", run, e.Sequence, prior)
				}
				prior = e.Sequence
				counts[e.Kind]++
				detail := ""
				switch e.Kind {
				case "state_ack":
					var p struct{ State string }
					if err := json.Unmarshal(e.Payload, &p); err != nil {
						t.Fatal(err)
					}
					detail = p.State
				case "terminal_outcome":
					var p executor.TerminalPayload
					if err := json.Unmarshal(e.Payload, &p); err != nil || p.Kind != executor.TerminalReportComplete {
						t.Errorf("successful envelope is not Complete: %v %v", p.Kind, err)
					}
				case "gate_evaluation":
					var p executor.GateEvaluationRecord
					if err := json.Unmarshal(e.Payload, &p); err != nil {
						t.Fatal(err)
					}
					detail = p.GateName
				case "run_state_mutation":
					var p struct{ Mutation executor.RunStateMutation }
					if err := json.Unmarshal(e.Payload, &p); err != nil {
						t.Fatal(err)
					}
					detail = p.Mutation.Kind
				}
				signature = append(signature, e.Kind+":"+detail)
				if d.Err != nil || executor.ValidateEventReceipt(e, d.Receipt) != nil {
					t.Errorf("required receipt %s: %+v %v", e.Kind, d.Receipt, d.Err)
				}
			} else {
				// Diagnostics keep their receive positions, including cancelled calls. Their
				// retirement is the return of this physical call, not an ordering watermark
				// from another delivery. All must retire before the final seal.
				switch e.Kind {
				case "run_start", "placement", "dispatch_to_start_latency", "renewal_observation", "workspace_renewal_record", "external_effect_observation", "output_tail", "gate_metrics":
				default:
					t.Errorf("unexpected optional diagnostic kind=%s", e.Kind)
				}
			}
		}
		wantSignature := []string{"state_ack:working", "progress:", "run_state_mutation:init", "run_state_mutation:begin_visit", "run_state_mutation:observe_session", "run_state_mutation:complete_visit", "gate_evaluation:acceptance_check", "state_ack:gate_check", "progress:", "progress:", "run_state_mutation:begin_visit", "run_state_mutation:observe_session", "run_state_mutation:complete_visit", "gate_evaluation:verification", "state_ack:delivered", "progress:", "terminal_outcome:", "workspace_disposition:"}
		if strings.Join(signature, "|") != strings.Join(wantSignature, "|") {
			t.Errorf("required payload receive order: got=%v want=%v", signature, wantSignature)
		}
		want := map[string]int{"state_ack": 3, "progress": 4, "run_state_mutation": 7, "gate_evaluation": 2, "terminal_outcome": 1, "workspace_disposition": 1}
		if fmt.Sprint(counts) != fmt.Sprint(want) {
			t.Errorf("required event population run=%s got=%v want=%v", run, counts, want)
		}
	}
}

// The negative control holds a real session diagnostic outside the recorder.
// A required event preempts its caller; the scheduled delivery remains real work.
func retirementControl(t *testing.T) {
	t.Helper()
	for file, decl := range map[string]string{
		"core/executor/event_session.go":         "func (s *RunEventSession) deliverFrozen(",
		"core/executor/runtime_output.go":        "func StartOutputFlushLoop(",
		"core/worker/run_once_renewal_events.go": "func (p *renewalEventPump) run(",
		"core/worker/run_once.go":                "func (r *RunOnceExecutor) RunOnce(",
		"core/worker/loop.go":                    "func (w *WorkerLoop) Run(",
	} {
		raw, err := os.ReadFile(filepath.Join(e2eutil.FindRepoRoot(), file))
		if err != nil || !strings.Contains(string(raw), decl) {
			t.Fatalf("retirement marker source drift %s: %v", file, err)
		}
	}
	record := newRecording()
	entered, release := make(chan struct{}), make(chan struct{})
	delayed := preEntrySink{next: record.wrap(acceptingSink{}), entered: entered, release: release}
	ref := executor.LeaseRef{Token: "private-census-token", Generation: "control-generation"}
	admission := executor.RunAdmission{RunID: "retirement-control", Placement: "adhoc", DispatchedAt: time.Now().UTC()}
	binding := executor.LeaseBinding{Run: executor.RunBinding{RunID: admission.RunID, Placement: admission.Placement, DispatchedAt: admission.DispatchedAt, Attempt: 1, Lease: ref}, Lease: ref, ExecutionID: "retirement-control"}
	session, err := executor.NewRunEventSession(binding, delayed, 1)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = session.Deliver(t.Context(), executor.RunEvent{Kind: "output_tail", Payload: []byte(`{"Output":"control"}`)})
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("real diagnostic did not reach pre-entry barrier")
	}
	if _, err := session.Deliver(t.Context(), executor.RunEvent{Kind: "progress", Payload: []byte(`{"Percentage":1}`)}); err != nil {
		t.Fatal(err)
	}
	<-done
	if pendingRunDeliveries() == "" {
		t.Fatal("retirement census missed real pre-entry diagnostic after caller return")
	}
	record.mu.Lock()
	captured := len(record.deliveries)
	record.mu.Unlock()
	if captured != 1 {
		t.Fatalf("pre-entry diagnostic was already recorded: %d", captured)
	}
	close(release)
	record.seal(t)
	record.mu.Lock()
	if len(record.deliveries) != 2 || record.deliveries[1].Event.Kind != "output_tail" || !record.deliveries[1].Returned {
		t.Error("late diagnostic receive position or retirement lost")
	}
	record.mu.Unlock()
	active := newRecording()
	activeEntered, activeRelease := make(chan struct{}), make(chan struct{})
	activeDone := make(chan struct{})
	go func() {
		defer close(activeDone)
		_, _ = active.wrap(preEntrySink{next: acceptingSink{}, entered: activeEntered, release: activeRelease}).Deliver(executor.WithLeaseBinding(t.Context(), binding), record.deliveries[1].Event)
	}()
	<-activeEntered
	active.mu.Lock()
	unreturned := len(active.deliveries) == 1 && !active.deliveries[0].Returned
	active.mu.Unlock()
	if !unreturned {
		t.Fatal("recorder missed already-entered active call")
	}
	close(activeRelease)
	<-activeDone
	active.seal(t)
	// A separate recorder tests the late-entry alarm without deliberately failing
	// the successful scenario recorder's teardown invariant.
	late := newRecording()
	late.sealed = true
	_, _ = late.wrap(acceptingSink{}).Deliver(executor.WithLeaseBinding(t.Context(), binding), record.deliveries[0].Event)
	late.mu.Lock()
	defer late.mu.Unlock()
	if late.late != 1 || len(late.deliveries) != 1 {
		t.Fatal("post-seal arrival was not retained and detected")
	}
}

type acceptingSink struct{}

func (acceptingSink) Deliver(_ context.Context, e executor.RunEvent) (executor.EventReceipt, error) {
	return executor.EventReceipt{EventID: e.EventID, Sequence: e.Sequence, Accepted: true, Guarantee: "local-observation-only", Event: &e}, nil
}

type preEntrySink struct {
	next    executor.EventSink
	entered chan struct{}
	release <-chan struct{}
}

func (s preEntrySink) Deliver(ctx context.Context, e executor.RunEvent) (executor.EventReceipt, error) {
	if e.Durability == "best-effort" {
		close(s.entered)
		<-s.release
	}
	return s.next.Deliver(ctx, e)
}

type auditHold struct {
	token, name string
	release     chan struct{}
}

func (r *recording) holdAudit(ctx context.Context, name string) error {
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok {
		return executor.ErrInvalidRunBinding
	}
	hold := &auditHold{token: binding.Lease.Token, name: name, release: make(chan struct{})}
	r.mu.Lock()
	r.pending[hold.token] = true
	r.mu.Unlock()
	select {
	case r.audits <- hold:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-hold.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	r.mu.Lock()
	delete(r.pending, hold.token)
	r.mu.Unlock()
	return nil
}
func (r *recording) beforeEffect(ctx context.Context) {
	binding, _ := executor.LeaseBindingFromContext(ctx)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pending[binding.Lease.Token] {
		r.unacknowledged++
	}
}
func (b *recordingWorker) RecordGateEvaluation(ctx context.Context, record executor.GateEvaluationRecord) error {
	if err := b.NativeWorker.RecordGateEvaluation(ctx, record); err != nil {
		return err
	}
	return b.record.holdAudit(ctx, record.GateName)
}
func (b *recordingWorker) EnterWorkflowState(ctx context.Context, token, from, to string) error {
	b.record.beforeEffect(ctx)
	return b.NativeWorker.EnterWorkflowState(ctx, token, from, to)
}
func (b *recordingAdhocReporter) RecordGateEvaluation(ctx context.Context, record executor.GateEvaluationRecord) error {
	if err := b.Reporter.RecordGateEvaluation(ctx, record); err != nil {
		return err
	}
	return b.record.holdAudit(ctx, record.GateName)
}
func (b *recordingAdhocReporter) EnterWorkflowState(ctx context.Context, token, from, to string) error {
	b.record.beforeEffect(ctx)
	return b.Reporter.EnterWorkflowState(ctx, token, from, to)
}

func (f *fixture) driveRecorded(r *recording, runs int) {
	f.t.Helper()
	for _, state := range []string{"working", "gate_check"} {
		entered := make([]*e2eutil.EngineObservation, 0, runs)
		for range runs {
			e := f.next()
			if e.Phase != "entered" || e.State != state {
				f.t.Fatalf("recorded engine order: %+v", e)
			}
			entered = append(entered, e)
		}
		if runs == 2 && (entered[0].CWD == entered[1].CWD || entered[0].PID == entered[1].PID) {
			f.t.Fatal("composed leases lack distinct concurrent engines")
		}
		for _, e := range entered {
			f.release(e)
		}
		for range runs {
			e := f.next()
			if e.Phase != "committed" || e.State != state {
				f.t.Fatalf("recorded engine commit order: %+v", e)
			}
			f.release(e)
		}
		holds := make([]*auditHold, 0, runs)
		for range runs {
			select {
			case hold := <-r.audits:
				holds = append(holds, hold)
			case <-time.After(e2eutil.WorkerTerminalTimeout):
				f.t.Fatal("real gate audit did not reach acknowledgement barrier")
			}
		}
		// The native audit already committed. Hold its response across an independent
		// read and a bounded negative observation; this is an acknowledgement test,
		// not a delay used as readiness. Reporter entries detect escaped dependents.
		var count int
		if err := f.pub.Env.DB.QueryRow("SELECT count(*) FROM task_queue WHERE status='leased'").Scan(&count); err != nil {
			f.t.Fatal(err)
		}
		timer := time.NewTimer(250 * time.Millisecond)
		select {
		case e := <-f.barrier.Events:
			timer.Stop()
			f.t.Errorf("engine advanced before gate audit acknowledgement: %+v", e)
			f.release(e)
		case <-timer.C:
		}
		r.mu.Lock()
		violations := r.unacknowledged
		r.mu.Unlock()
		if violations != 0 {
			f.t.Errorf("dependent effect before gate audit acknowledgement=%d", violations)
		}
		want := "acceptance_check"
		if state == "gate_check" {
			want = "verification"
		}
		for _, hold := range holds {
			if hold.name != want {
				f.t.Errorf("acknowledgement gate=%s want=%s", hold.name, want)
			}
			close(hold.release)
		}
	}
}

func assertReporterCapabilities(t *testing.T, base, wrapped executor.TaskSource) {
	t.Helper()
	capabilities := func(source executor.TaskSource) [3]bool {
		_, state := source.(executor.WorkflowStateReporter)
		_, audit := source.(executor.GateEvaluationRecorder)
		_, output := source.(executor.OutputReporter)
		return [3]bool{state, audit, output}
	}
	if got, want := capabilities(wrapped), capabilities(base); got != want || !got[0] || !got[1] {
		t.Fatalf("physical reporter capability parity: got=%v want=%v", got, want)
	}
}
