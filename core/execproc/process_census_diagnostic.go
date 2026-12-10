package execproc

import (
	"context"
	"fmt"
	"math"
	"sync/atomic"
	"time"
)

// ProcessCensusDiagnosticProbe optionally reports coarse progress for the same
// Census call. Implementations publish synchronously before returning.
// Diagnostics never authorize ownership, recovery, signalling or absence.
type ProcessCensusDiagnosticProbe interface {
	CensusWithDiagnostics(context.Context, *CensusDiagnosticRecorder) ([]ProcessIdentity, error)
}

// CensusPhase identifies a fixed work bracket, not an OS-specific operation.
type CensusPhase uint8

const (
	CensusAcquisition CensusPhase = iota
	CensusDecode
	CensusProjection
	// Optional acquisition sub-phases, retained for the last fetch attempt.
	CensusAcquisitionQuery
	CensusAcquisitionRead
	censusPhaseCount
)

// CensusMetricsUnavailable distinguishes missing metrics from zero activity.
const CensusMetricsUnavailable uint8 = 1

const (
	CensusDiagnosticComplete uint32 = 1 << iota
	CensusDiagnosticClockInvalid
)

// CensusDiagnostic is a frozen, fixed-size observation. PhaseValid has entry/exit
// bits at 2*phase and 2*phase+1. ActivePhase is one plus the phase whose exit was
// unobserved at the checkpoint, never a claim about current execution. Zero means
// no such observation. Metrics are unavailable, not zero activity.
type CensusDiagnostic struct {
	Spans [censusPhaseCount]struct {
		EnterNS int64 `json:"enter_ns"`
		ExitNS  int64 `json:"exit_ns"`
	} `json:"spans"`
	Version       uint8  `json:"version"`
	PhaseValid    uint16 `json:"phase_valid"`
	ActivePhase   uint8  `json:"active_phase"`
	MetricsStatus uint8  `json:"metrics_status"`
	Flags         uint32 `json:"flags"`
}

// CensusDiagnosticRecorder has one worker writer and bounded, nonblocking
// snapshot readers. It retains no event history or runtime metric buffers.
type CensusDiagnosticRecorder struct {
	origin   time.Time
	slots    [censusPhaseCount][2]atomic.Int64
	complete atomic.Bool
	flags    atomic.Uint32

	fetchAttempts   atomic.Uint64
	attemptSequence atomic.Uint64 // odd while the single writer clears sub-spans
}

func newCensusDiagnosticRecorder(origin time.Time) *CensusDiagnosticRecorder {
	return &CensusDiagnosticRecorder{origin: origin}
}

// Begin records entry to a phase; nil recorders leave ordinary calls unchanged.
func (r *CensusDiagnosticRecorder) Begin(phase CensusPhase) {
	if r != nil {
		r.recordAt(phase, false, time.Since(r.origin).Nanoseconds())
	}
}

// End records the exit bookend, including error returns.
func (r *CensusDiagnosticRecorder) End(phase CensusPhase) {
	if r != nil {
		r.recordAt(phase, true, time.Since(r.origin).Nanoseconds())
	}
}

// RecordFetchAttempts publishes the fetch attempts a census actually started.
// Call at the start of each attempt, before any potentially blocking work.
// The first attempt is one; zero means no count was recorded. Each call clears
// both optional acquisition sub-spans, retaining only the attempt in flight.
// A snapshot overlapping the reset omits both sub-spans rather than mixing attempts.
func (r *CensusDiagnosticRecorder) RecordFetchAttempts(n uint64) {
	if r != nil {
		r.attemptSequence.Add(1)
		for _, phase := range [...]CensusPhase{CensusAcquisitionQuery, CensusAcquisitionRead} {
			r.slots[phase][0].Store(0)
			r.slots[phase][1].Store(0)
		}
		r.fetchAttempts.Store(n)
		r.attemptSequence.Add(1)
	}
}

func (r *CensusDiagnosticRecorder) recordAt(phase CensusPhase, exit bool, ns int64) {
	if phase >= censusPhaseCount || ns < 0 || ns == math.MaxInt64 {
		r.flags.Or(CensusDiagnosticClockInvalid)
		return
	}
	index := 0
	if exit {
		index = 1
	}
	r.slots[phase][index].Store(ns + 1)
}
func (r *CensusDiagnosticRecorder) readSlots(load func(*atomic.Int64) int64) [censusPhaseCount][2]int64 {
	raw, _ := r.readAttemptSlots(load)
	return raw
}

func (r *CensusDiagnosticRecorder) readAttemptSlots(load func(*atomic.Int64) int64, expected ...uint64) (raw [censusPhaseCount][2]int64, attempts uint64) {
	if r != nil {
		sequence := r.attemptSequence.Load()
		if len(expected) > 0 {
			sequence = expected[0]
		}
		attempts = r.fetchAttempts.Load()
		for i := int(censusPhaseCount) - 1; i >= 0; i-- {
			raw[i][1] = load(&r.slots[i][1])
			raw[i][0] = load(&r.slots[i][0])
		}
		if sequence&1 != 0 || sequence != r.attemptSequence.Load() {
			raw[CensusAcquisitionQuery] = [2]int64{}
			raw[CensusAcquisitionRead] = [2]int64{}
			attempts = 0
		}
	}
	return raw, attempts
}
func (r *CensusDiagnosticRecorder) snapshotAt(complete bool, flags uint32, checkpoint int64, raw [censusPhaseCount][2]int64) *CensusDiagnostic {
	if r == nil {
		return nil
	}
	d := &CensusDiagnostic{Version: 2, MetricsStatus: CensusMetricsUnavailable, Flags: flags}
	if complete {
		d.Flags |= CensusDiagnosticComplete
	}
	for i, pair := range raw {
		entry, exit := initialOffset(pair[0]), initialOffset(pair[1])
		if entry == nil {
			continue
		}
		if *entry < 0 || (exit != nil && *exit < *entry) {
			d.Flags |= CensusDiagnosticClockInvalid
			continue
		}
		if *entry > checkpoint {
			continue
		}
		d.Spans[i].EnterNS = *entry
		d.PhaseValid |= 1 << uint(2*i)
		if exit != nil && *exit <= checkpoint {
			d.Spans[i].ExitNS = *exit
			d.PhaseValid |= 2 << uint(2*i)
		} else {
			d.ActivePhase = uint8(i + 1)
		}
	}
	return d
}
func (d *CensusDiagnostic) duration(phase CensusPhase, checkpoint int64) (int64, bool, bool) {
	if d == nil || phase >= censusPhaseCount || d.Flags&CensusDiagnosticClockInvalid != 0 || d.PhaseValid&(1<<(2*phase)) == 0 {
		return 0, false, false
	}
	end := d.Spans[phase].ExitNS
	pending := d.PhaseValid&(2<<(2*phase)) == 0
	if pending {
		end = checkpoint
	}
	if end < d.Spans[phase].EnterNS {
		return 0, false, false
	}
	return end - d.Spans[phase].EnterNS, true, pending
}
func (d *CensusDiagnostic) phaseText(phase CensusPhase, checkpoint int64) string {
	ns, ok, pending := d.duration(phase, checkpoint)
	if !ok {
		return "-"
	}
	s := fmt.Sprintf("%dus", ns/int64(time.Microsecond))
	if pending {
		s += "+"
	}
	return s
}
func (d *CensusDiagnostic) compact(checkpoint int64) string {
	if d == nil {
		return ""
	}
	state := "between"
	if d.Flags&CensusDiagnosticComplete != 0 {
		state = "done"
	} else if d.ActivePhase > 0 {
		state = []string{"a?", "d?", "p?", "q?", "rd?"}[d.ActivePhase-1]
	}
	bad := ""
	if d.Flags&CensusDiagnosticClockInvalid != 0 {
		bad = ",k=bad"
	}
	return fmt.Sprintf(",a=%s,dcd=%s,p=%s,q=%s,rd=%s,s=%s,m=na%s", d.phaseText(CensusAcquisition, checkpoint), d.phaseText(CensusDecode, checkpoint), d.phaseText(CensusProjection, checkpoint), d.phaseText(CensusAcquisitionQuery, checkpoint), d.phaseText(CensusAcquisitionRead, checkpoint), state, bad)
}
func (d *InitialSampleDiagnostic) short(site string) string {
	if d.Probe == nil {
		return "; " + site + "_phase=attached"
	}
	if d.Probe.Flags&CensusDiagnosticClockInvalid != 0 {
		return "; " + site + "_phase=?!"
	}
	state := "between"
	if d.Probe.Flags&CensusDiagnosticComplete != 0 {
		state = "done"
	} else if d.Probe.ActivePhase > 0 {
		state = []string{"a?", "d?", "p?", "q?", "rd?"}[d.Probe.ActivePhase-1]
	}
	return fmt.Sprintf("; %s_phase[q=%s,rd=%s,s=%s]", site, d.Probe.phaseText(CensusAcquisitionQuery, d.SnapshotElapsedNS), d.Probe.phaseText(CensusAcquisitionRead, d.SnapshotElapsedNS), state)
}
