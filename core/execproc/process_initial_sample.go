package execproc

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"
)

// InitialSampleDiagnostic attributes a failed initial census without changing its
// outcome. Times are monotonic nanosecond offsets/durations, never timestamps.
// Nil phases were not observed at SnapshotElapsedNS; nil RetryCount is unknown.
// A completion observed after this snapshot cannot change published evidence.
type InitialSampleDiagnostic struct {
	Probe                   *CensusDiagnostic `json:"probe,omitempty"`
	DeadlineAfterNS         int64             `json:"deadline_after_ns"`
	WallToDeadlineNS        *int64            `json:"wall_to_deadline_ns"`
	SampleElapsedNS         int64             `json:"sample_elapsed_ns"`
	GoroutineStartLatencyNS *int64            `json:"goroutine_start_latency_ns"`
	CensusEnterNS           *int64            `json:"census_enter_ns"`
	CensusExitNS            *int64            `json:"census_exit_ns"`
	RetryCount              *uint64           `json:"retry_count"`
	ReturnedAfterDeadline   *bool             `json:"returned_after_deadline"`
	SnapshotElapsedNS       int64             `json:"snapshot_elapsed_ns"`
}

// CensusSampleDiagnostic shares the established initial-sample wire shape.
type CensusSampleDiagnostic = InitialSampleDiagnostic

type initialSampleKey struct{}
type initialSampleTrace struct {
	probe                       *CensusDiagnosticRecorder // attached before worker launch; immutable pointer
	origin                      time.Time
	deadline, enqueued, elapsed int64 // caller-owned, immutable before publication
	wall                        *int64
	// Zero means unset. Stores encode elapsed nanoseconds + 1, so an event at
	// offset zero remains distinguishable from an event not yet observed.
	// Only the worker writes these; finalization reads them without waiting.
	started, entered, exited atomic.Int64
}

func (t *initialSampleTrace) mark(dst *atomic.Int64) {
	dst.Store(time.Since(t.origin).Nanoseconds() + 1)
}
func initialOffset(encoded int64) *int64 {
	if encoded == 0 {
		return nil
	}
	value := encoded - 1
	return &value
}
func (t *initialSampleTrace) snapshot() *InitialSampleDiagnostic {
	if t == nil {
		return nil
	}
	return t.snapshotUsing(func() int64 { return time.Since(t.origin).Nanoseconds() }, (*atomic.Int64).Load)
}

// snapshotUsing keeps deterministic reader interleavings outside worker paths.
// Completion is loaded before slots and never upgraded after reading them.
func (t *initialSampleTrace) snapshotUsing(now func() int64, load func(*atomic.Int64) int64) *InitialSampleDiagnostic {
	exit := initialOffset(load(&t.exited))
	complete, flags := false, uint32(0)
	var epoch uint64
	if t.probe != nil {
		complete = t.probe.complete.Load()
		flags = t.probe.flags.Load()
		epoch = t.probe.attemptSequence.Load()
	}
	checkpoint := now()
	slots, attempts := t.probe.readAttemptSlots(load, epoch)
	entry, start := initialOffset(load(&t.entered)), initialOffset(load(&t.started))
	for _, offset := range []**int64{&exit, &entry, &start} {
		if *offset != nil && **offset > checkpoint {
			*offset = nil
		}
	}
	d := &InitialSampleDiagnostic{Probe: t.probe.snapshotAt(complete, flags, checkpoint, slots), DeadlineAfterNS: t.deadline, SampleElapsedNS: t.elapsed, CensusEnterNS: entry, CensusExitNS: exit, SnapshotElapsedNS: checkpoint}
	if attempts > 0 {
		retries := attempts - 1
		d.RetryCount = &retries
	}
	if t.wall != nil {
		wall := *t.wall
		d.WallToDeadlineNS = &wall
	}
	if start != nil {
		latency := *start - t.enqueued
		d.GoroutineStartLatencyNS = &latency
	}
	if exit != nil {
		late := *exit > t.deadline
		d.ReturnedAfterDeadline = &late
	}
	return d
}
func initialDuration(ns *int64) string {
	if ns == nil {
		return "pending"
	}
	return time.Duration(*ns).String()
}
func (d *InitialSampleDiagnostic) compact() string { return d.compactSite("initial") }

func (d *InitialSampleDiagnostic) compactSite(site string) string {
	late, retries := "pending", "unknown"
	if d.ReturnedAfterDeadline != nil {
		late = fmt.Sprint(*d.ReturnedAfterDeadline)
	}
	if d.RetryCount != nil {
		retries = fmt.Sprint(*d.RetryCount)
	}
	base := fmt.Sprintf("; %s_phase[d=%s,w=%s,g=%s,c=%s..%s,r=%s,late=%s", site, time.Duration(d.DeadlineAfterNS), initialDuration(d.WallToDeadlineNS), initialDuration(d.GoroutineStartLatencyNS), initialDuration(d.CensusEnterNS), initialDuration(d.CensusExitNS), retries, late)
	return base + d.Probe.compact(d.SnapshotElapsedNS) + "]"
}

func sampleTraceContext(ctx context.Context, probe ProcessIdentityProbe) (context.Context, *initialSampleTrace) {
	origin := time.Now()
	deadline, _ := ctx.Deadline()
	trace := &initialSampleTrace{origin: origin}
	if !deadline.IsZero() {
		trace.deadline = deadline.Sub(origin).Nanoseconds()
	}
	if _, ok := probe.(ProcessCensusDiagnosticProbe); ok {
		trace.probe = newCensusDiagnosticRecorder(origin)
	}
	return context.WithValue(ctx, initialSampleKey{}, trace), trace
}

func (t *initialSampleTrace) finish(ctx context.Context) {
	t.elapsed = time.Since(t.origin).Nanoseconds()
	if ctx.Err() == context.DeadlineExceeded {
		t.wall = &t.elapsed
	}
}
