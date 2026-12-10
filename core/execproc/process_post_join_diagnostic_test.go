//go:build darwin || linux

package execproc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

type postJoinDiagnosticProbe struct {
	calls   int
	recover bool
}

type mutatingJoinObserver struct{ failure error }

func (*mutatingJoinObserver) BeforeStart(context.Context, string) error      { return nil }
func (*mutatingJoinObserver) Started(context.Context, ProcessIdentity) error { return nil }
func (o *mutatingJoinObserver) Finished(_ context.Context, e ProcessEvidence) error {
	if e.PostJoinSample != nil && e.PostJoinSample.Probe != nil {
		e.PostJoinSample.Probe.Version = 99
	}
	return o.failure
}

func TestPostJoinDiagnosticErrorPropagation(t *testing.T) {
	for _, persistFails := range []bool{false, true} {
		t.Run(map[bool]string{false: "drain", true: "persistence"}[persistFails], func(t *testing.T) {
			sampler, _, _ := samplerFixture(t)
			tracked, finish := coalescingCommand(t, sampler)
			tracked.probe = &postJoinDiagnosticProbe{}
			observer := &mutatingJoinObserver{}
			if persistFails {
				observer.failure = errors.New("persistence refused")
			}
			tracked.observer = observer
			_, err := finish()
			var observation *ProcessObservationError
			if !errors.As(err, &observation) || observation.PostJoinSample == nil || observation.PostJoinSample.Probe.Version != 2 {
				t.Fatalf("error trace not isolated: %+v %v", observation, err)
			}
			want := "PROCESS_DRAIN_UNCONFIRMED"
			if persistFails {
				want = "PROCESS_EVIDENCE_PERSIST_FAILED"
			}
			if observation.Reason != want {
				t.Fatalf("error reason=%s want=%s", observation.Reason, want)
			}
			raw, _ := json.Marshal(observation)
			if !strings.Contains(string(raw), `"post_join_sample"`) || strings.Contains(string(raw), `"Evidence"`) {
				t.Fatalf("error JSON: %s", raw)
			}
		})
	}
}

type blockedPeriodicSource struct{ entered, release chan struct{} }

func (s *blockedPeriodicSource) Snapshot(context.Context, []ProcessCensusScope) (ProcessCensusSnapshot, error) {
	close(s.entered)
	<-s.release
	return initialDiagnosticSnapshot{}, nil
}

func TestPostJoinDiagnosticIndependentSampler(t *testing.T) {
	source := &blockedPeriodicSource{entered: make(chan struct{}), release: make(chan struct{})}
	sampler := NewProcessCensusSampler(source)
	clock := &samplerTestClock{now: time.Now()}
	sampler.clock = clock
	_, finish := coalescingCommand(t, sampler)
	released := false
	defer func() {
		if !released {
			close(source.release)
		}
	}()
	advanced := make(chan struct{})
	go func() { clock.advance(5 * time.Millisecond); close(advanced) }()
	select {
	case <-source.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("periodic acquisition not entered")
	}
	evidence, err := finish()
	if err != nil || !evidence.DrainKnown {
		t.Fatalf("post-join queued behind shared acquisition: evidence=%+v err=%v", evidence, err)
	}
	before, _ := json.Marshal(evidence)
	close(source.release)
	released = true
	select {
	case <-advanced:
	case <-time.After(5 * time.Second):
		t.Fatal("periodic worker did not return")
	}
	after, _ := json.Marshal(evidence)
	if string(before) != string(after) {
		t.Fatal("late periodic result changed frozen evidence")
	}
}

func TestPostJoinDiagnosticAttemptReset(t *testing.T) {
	r := newCensusDiagnosticRecorder(time.Now())
	r.RecordFetchAttempts(1)
	r.recordAt(CensusAcquisitionRead, false, 1)
	trace := &initialSampleTrace{probe: r}
	d := trace.snapshotUsing(func() int64 { return 100 }, (*atomic.Int64).Load)
	if d.Probe.Version != 2 || d.Probe.PhaseValid&(3<<6) != 0 {
		t.Fatalf("bad attempt: %+v", d)
	}
	changed := false
	d = trace.snapshotUsing(func() int64 { return 100 }, func(slot *atomic.Int64) int64 {
		value := slot.Load()
		if !changed && slot == &r.slots[CensusAcquisitionRead][1] {
			changed = true
			r.RecordFetchAttempts(2)
			r.recordAt(CensusAcquisitionQuery, false, 50)
		}
		return value
	})
	if d.RetryCount != nil || d.Probe.PhaseValid&(15<<6) != 0 {
		t.Fatalf("mixed attempt reset: %+v", d)
	}
	frozen, _ := json.Marshal(d)
	r.RecordFetchAttempts(3)
	after, _ := json.Marshal(d)
	if string(frozen) != string(after) {
		t.Fatal("late attempt mutation")
	}
}

func TestPostJoinDiagnosticCheckpointAndBudget(t *testing.T) {
	if processCleanupBudget != 2*time.Second {
		t.Fatalf("proof budget changed: %s", processCleanupBudget)
	}
	r := &CensusDiagnosticRecorder{}
	r.RecordFetchAttempts(1)
	r.recordAt(CensusAcquisitionRead, false, 10)
	trace := &initialSampleTrace{probe: r}
	d := trace.snapshotUsing(func() int64 {
		r.RecordFetchAttempts(2)
		r.recordAt(CensusAcquisitionQuery, false, 110)
		return 100
	}, (*atomic.Int64).Load)
	if d.RetryCount != nil || d.Probe.PhaseValid&(15<<6) != 0 {
		t.Fatalf("future attempt leaked past checkpoint: %+v", d)
	}
}

func TestPostJoinDiagnosticReasonTiers(t *testing.T) {
	r := &CensusDiagnosticRecorder{}
	r.RecordFetchAttempts(2)
	r.recordAt(CensusAcquisitionQuery, false, 0)
	post := (&initialSampleTrace{probe: r}).snapshotUsing(func() int64 { return 2000000000 }, (*atomic.Int64).Load)
	initial := &InitialSampleDiagnostic{Probe: &CensusDiagnostic{Version: 2, Flags: CensusDiagnosticComplete}}
	wantPost := "; post_join_phase[q=2000000us+,rd=-,s=q?]"
	if post.short("post_join") != wantPost {
		t.Fatal(post.short("post_join"))
	}
	full := initial.compactSite("initial") + post.compactSite("post_join")
	short := initial.short("initial") + wantPost
	for _, tc := range []struct {
		budget int
		want   string
	}{
		{len(full), full}, {len(short), short}, {len(wantPost), wantPost}, {0, ""},
	} {
		if got := sampleReasonSuffix(tc.budget, initial, post); got != tc.want {
			t.Fatalf("budget=%d got=%s want=%s", tc.budget, got, tc.want)
		}
	}
	// A longer post-join duration leaves room only for the initial short form.
	post.Probe.Spans[CensusAcquisitionQuery].EnterNS = 0
	post.SnapshotElapsedNS = 1 << 62
	if got := sampleReasonSuffix(len(initial.short("initial")), initial, post); got != initial.short("initial") {
		t.Fatalf("initial-only suffix: %s", got)
	}
}

func (*postJoinDiagnosticProbe) Capture(context.Context, int) (ProcessIdentity, error) {
	return ProcessIdentity{}, errors.New("unused")
}
func (p *postJoinDiagnosticProbe) Census(ctx context.Context) ([]ProcessIdentity, error) {
	p.calls++
	if p.recover && p.calls > 1 {
		return nil, nil
	}
	if p.recover {
		return nil, &CensusSnapshotUnavailableError{Err: syscall.EIO}
	}
	return nil, errors.New("post-join unavailable")
}
func (p *postJoinDiagnosticProbe) CensusWithDiagnostics(ctx context.Context, r *CensusDiagnosticRecorder) ([]ProcessIdentity, error) {
	r.Begin(CensusAcquisition)
	r.Begin(CensusAcquisitionRead)
	rows, err := p.Census(ctx)
	r.End(CensusAcquisitionRead)
	r.End(CensusAcquisition)
	return rows, err
}

func TestPostJoinDiagnosticWire(t *testing.T) {
	for _, recoverOutage := range []bool{false, true} {
		t.Run(map[bool]string{false: "sticky", true: "recovered"}[recoverOutage], func(t *testing.T) {
			p := &postJoinDiagnosticProbe{recover: recoverOutage}
			tracked := descendantTracker(p)
			ctx, cancel := context.WithTimeout(t.Context(), processCleanupBudget)
			defer cancel()
			e := tracked.drain(ctx)
			raw, _ := json.Marshal(e)
			var wire map[string]json.RawMessage
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatal(err)
			}
			post, ok := wire["post_join_sample"]
			if !ok {
				t.Fatalf("missing failed post-join trace: %s", raw)
			}
			var d InitialSampleDiagnostic
			if err := json.Unmarshal(post, &d); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), `"fetch_path"`) || strings.Contains(e.Reason, "fp=") {
				t.Fatalf("constant path marker retained: %s", raw)
			}
			if d.Probe == nil || d.Probe.Version != 2 || d.CensusEnterNS == nil || d.CensusExitNS == nil || d.DeadlineAfterNS <= 0 || d.DeadlineAfterNS > int64(processCleanupBudget) {
				t.Fatalf("bad trace: %s", post)
			}
			if e.DrainKnown != recoverOutage || !strings.Contains(e.Reason, "post_join_phase[") || len(e.Reason) > 512 || !utf8.ValidString(e.Reason) {
				t.Fatalf("policy/reason changed: %+v", e)
			}
			copy := copyProcessEvidence(e)
			before, _ := json.Marshal(copy)
			e.PostJoinSample.Probe.Version = 99
			after, _ := json.Marshal(copy)
			if string(before) != string(after) {
				t.Fatal("post-join trace aliases observer evidence")
			}
		})
	}
}

func TestPostJoinDiagnosticCompatibility(t *testing.T) {
	for _, version := range []int{1, 2, 3} {
		var old ProcessEvidence
		input := fmt.Sprintf(`{"initial_sample":{"probe":{"version":%d,"fetch_path":"previous_count"},"deadline_after_ns":2000000000},"drain_known":false}`, version)
		if err := json.Unmarshal([]byte(input), &old); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(old)
		if strings.Contains(string(raw), "post_join_sample") || strings.Contains(string(raw), "fetch_path") || int(old.InitialSample.Probe.Version) != version {
			t.Fatalf("legacy receipt changed: %s", raw)
		}
	}
	tracked := descendantTracker(&postJoinDiagnosticProbe{})
	tracked.initialSample = &initialSampleTrace{origin: time.Now(), probe: newCensusDiagnosticRecorder(time.Now())}
	for i := 0; i < 10; i++ {
		tracked.recordIssue(strings.Repeat("x", i+1), strings.Repeat("cause", 40))
	}
	e := tracked.drain(t.Context())
	if len(e.Reason) > 512 || !utf8.ValidString(e.Reason) || !strings.Contains(e.Reason, "post_join_phase") {
		t.Fatalf("shared reason budget: %s", e.Reason)
	}
}
