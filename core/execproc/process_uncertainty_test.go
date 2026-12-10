//go:build darwin || linux

package execproc

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

type censusSequenceProbe struct {
	errors []error
	calls  int
}

func (*censusSequenceProbe) Capture(context.Context, int) (ProcessIdentity, error) {
	return ProcessIdentity{}, errors.New("unused")
}

func (p *censusSequenceProbe) Census(context.Context) ([]ProcessIdentity, error) {
	p.calls++
	if p.calls <= len(p.errors) {
		return nil, p.errors[p.calls-1]
	}
	return nil, nil
}

func TestCensusOutageClassificationIsWholeSampleOnly(t *testing.T) {
	for _, cause := range []error{syscall.EIO, syscall.EINTR, syscall.EAGAIN} {
		marked := &CensusSnapshotUnavailableError{Err: fmt.Errorf("list: %w", cause)}
		if !IsCensusSnapshotUnavailable(marked) || !errors.Is(marked, cause) {
			t.Fatalf("lost list classification/cause: %v", marked)
		}
		for _, err := range []error{cause, errors.Join(marked, errors.New("row uncertain")), &CensusSnapshotUnavailableError{Err: errors.Join(cause, syscall.EPERM)}} {
			if IsCensusSnapshotUnavailable(err) {
				t.Fatalf("non-whole outage accepted: %v", err)
			}
		}
	}
	for _, cause := range []error{nil, syscall.EPERM, syscall.ESRCH, context.DeadlineExceeded} {
		if IsCensusSnapshotUnavailable(&CensusSnapshotUnavailableError{Err: cause}) {
			t.Fatalf("nonqualifying cause: %v", cause)
		}
	}
}

func TestPostJoinOutageRetryBoundAndStickyErrors(t *testing.T) {
	outage := &CensusSnapshotUnavailableError{Err: syscall.EIO}
	for _, tc := range []struct {
		name      string
		errors    []error
		wantCalls int
		drain     bool
	}{
		{"one", []error{outage}, 2, true},
		{"two", []error{outage, outage}, 3, true},
		{"exhausted", []error{outage, outage, outage}, 3, false},
		{"unclassified", []error{syscall.EIO}, 1, false},
		{"mixed", []error{errors.Join(outage, errors.New("row uncertain"))}, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe := &censusSequenceProbe{errors: tc.errors}
			tracked := descendantTracker(probe)
			evidence := tracked.drain(t.Context())
			if evidence.DrainKnown != tc.drain || probe.calls != tc.wantCalls {
				t.Fatalf("calls=%d evidence=%+v", probe.calls, evidence)
			}
			if tc.drain && (!strings.Contains(evidence.Reason, "process census recovered") || !strings.Contains(evidence.Reason, fmt.Sprintf("outages=%d", len(tc.errors)))) {
				t.Fatalf("recovery count lost: %q", evidence.Reason)
			}
		})
	}
	for _, err := range []error{syscall.EIO, errors.New("unverifiable row"), errors.Join(outage, syscall.EPERM)} {
		tracked := descendantTracker(&censusSequenceProbe{})
		tracked.recordSampleFailure("initial_sample", outage)
		tracked.recordSampleFailure("periodic_sample", err)
		if tracked.drain(t.Context()).DrainKnown {
			t.Fatalf("later empty census erased error: %v", err)
		}
	}
	tracked := descendantTracker(&censusSequenceProbe{})
	tracked.recordSampleFailure("initial_sample", outage)
	tracked.recordDescendants([]ProcessIdentity{tracked.leader, {PID: 4200, ParentPID: 4100}})
	if evidence := tracked.drain(t.Context()); evidence.DrainKnown || strings.Contains(evidence.Reason, "process census recovered") || !strings.Contains(evidence.Reason, "outages=1") || !strings.Contains(evidence.Reason, "descendant_missing_birth") {
		t.Fatalf("outage recovery erased identity anomaly: %+v", evidence)
	}
}

func TestRecoveryReasonPreservesMarkerAndCountsUnderTruncation(t *testing.T) {
	for _, length := range []int{0, 1, 127, 128, 129, 511, 512, 513, 10000} {
		for _, unit := range []string{"x", "界", "\xff\n\t"} {
			tracked := descendantTracker(&censusSequenceProbe{})
			cause := fmt.Errorf("%s: %w", strings.Repeat(unit, length), syscall.EIO)
			for _, site := range []string{"initial_sample", "periodic_sample", "post_join_sample"} {
				for range 100 {
					tracked.recordSampleFailure(site, &CensusSnapshotUnavailableError{Err: cause})
				}
			}
			reason := tracked.drain(t.Context()).Reason
			if len(reason) > 512 || !utf8.ValidString(reason) || strings.ContainsAny(reason, "\n\t") || !strings.HasPrefix(reason, "process census recovered; outages=300") {
				t.Fatalf("truncation lost mandatory evidence: length=%d unit=%q reason=%q", length, unit, reason)
			}
			for _, site := range []string{"initial_sample", "periodic_sample", "post_join_sample"} {
				if !strings.Contains(reason, site+"_unavailable=100") {
					t.Fatalf("site count truncated: %q", reason)
				}
			}
			if reason != tracked.diagnosticReason("", true, nil) {
				t.Fatal("reason ordering not deterministic")
			}
		}
	}
	tracked := descendantTracker(&censusSequenceProbe{})
	tracked.outages = ^uint64(0)
	tracked.recordSampleFailure("initial_sample", &CensusSnapshotUnavailableError{Err: syscall.EIO})
	if reason := tracked.drain(t.Context()).Reason; !strings.HasPrefix(reason, fmt.Sprintf("process census recovered; outages=%d", ^uint64(0))) || len(reason) > 512 {
		t.Fatalf("large counter lost or overflowed: %q", reason)
	}
}

func TestIdentityAnomaliesStayStickyAfterEmptyCensus(t *testing.T) {
	for _, tc := range []struct {
		name          string
		retained, row ProcessIdentity
		want          string
	}{
		{"retained-birth", ProcessIdentity{PID: 4200, Birth: "old"}, ProcessIdentity{PID: 4200, Birth: "new"}, "retained_birth_mismatch"},
		{"retained-missing", ProcessIdentity{PID: 4200, Birth: "old"}, ProcessIdentity{PID: 4200}, "retained_missing_birth"},
		{"retained-invalid", ProcessIdentity{PID: 1, Birth: "old"}, ProcessIdentity{PID: 1, Birth: "old"}, "retained_invalid_pid"},
		{"descendant-invalid", ProcessIdentity{}, ProcessIdentity{PID: 1, ParentPID: 4100, Birth: "child"}, "descendant_invalid_pid"},
		{"descendant-missing", ProcessIdentity{}, ProcessIdentity{PID: 4200, ParentPID: 4100}, "descendant_missing_birth"},
		{"descendant-conflict", ProcessIdentity{PID: 4200, Birth: "old"}, ProcessIdentity{PID: 4200, ParentPID: 4100, Birth: "new"}, "descendant_birth_mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe := &descendantProbe{}
			tracked := descendantTracker(probe)
			if tc.retained.PID != 0 {
				tracked.owned[tc.retained.PID] = tc.retained
			}
			tracked.recordDescendants([]ProcessIdentity{tracked.leader, tc.row})
			evidence := tracked.drain(t.Context())
			if evidence.DrainKnown || !strings.Contains(evidence.Reason, tc.want) {
				t.Fatalf("identity anomaly erased or unnamed: %+v", evidence)
			}
			if len(probe.signals) != 0 {
				t.Fatal("unknown identity authorized signalling")
			}
		})
	}
}

func TestSurvivorReasonIsBoundedUTF8(t *testing.T) {
	for _, birth := range []string{strings.Repeat("界", 1000), strings.Repeat("x", 1000) + "\xff"} {
		child := ProcessIdentity{PID: 4200, Birth: birth, Group: 4200}
		probe := &descendantProbe{rows: []ProcessIdentity{child}}
		tracked := descendantTracker(probe)
		tracked.owned[child.PID] = child
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		evidence := tracked.drain(ctx)
		cancel()
		if evidence.DrainKnown || len(evidence.Reason) > 512 || !utf8.ValidString(evidence.Reason) {
			t.Fatalf("unbounded or invalid reason: bytes=%d valid=%v", len(evidence.Reason), utf8.ValidString(evidence.Reason))
		}
	}
}
