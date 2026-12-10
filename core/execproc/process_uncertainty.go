package execproc

import (
	"errors"
	"fmt"
	"sort"
	"syscall"

	"wefthq.dev/weft/core/internal/boundedtext"
)

// CensusSnapshotUnavailableError marks a failure to acquire the whole process
// list, before reading any rows. Hosts may emit it only for EIO/EINTR/EAGAIN at
// that boundary. It is a missing observation, never evidence of process death.
// Only a successful post-join census covering all retained identities, with no
// other anomaly, may supersede this history. Row errors must never use it.
type CensusSnapshotUnavailableError struct{ Err error }

func (e *CensusSnapshotUnavailableError) Error() string {
	return fmt.Sprintf("process census snapshot unavailable: %v", e.Err)
}

func (e *CensusSnapshotUnavailableError) Unwrap() error { return e.Err }

// IsCensusSnapshotUnavailable accepts an explicit whole-sample marker only.
// Joined errors are deliberately not searched: a recoverable fragment cannot
// erase a different failure. The cause must be a single chain ending in one of
// the permitted errnos, not a joined error or a custom errors.Is assertion.
func IsCensusSnapshotUnavailable(err error) bool {
	marked, ok := err.(*CensusSnapshotUnavailableError)
	if !ok || marked == nil {
		return false
	}
	cause := marked.Err
	for depth := 0; cause != nil && depth < 64; depth++ {
		if cause == syscall.EIO || cause == syscall.EINTR || cause == syscall.EAGAIN {
			return true
		}
		cause = errors.Unwrap(cause)
	}
	return false
}

const processReasonLimit = 512

type processIssue struct {
	count  uint64
	detail string
}

// boundedProcessText keeps diagnostics single-line, valid UTF-8 and bounded in
// bytes. Mandatory recovery/count fields are formatted before optional detail.
func boundedProcessText(value string, limit int) string {
	text, _ := boundedtext.Normalize(value, limit)
	return text
}

// recordIssue requires t.mu. Callers use a fixed vocabulary, so the map and
// retained details are bounded independently of the number of samples.
func (t *observedCommand) recordIssue(kind, detail string) {
	if t.issues == nil {
		t.issues = make(map[string]processIssue)
	}
	issue := t.issues[kind]
	if issue.count == 0 {
		issue.detail = boundedProcessText(detail, 128)
	}
	if issue.count < ^uint64(0) {
		issue.count++
	}
	t.issues[kind] = issue
}

func (t *observedCommand) recordSampleFailure(site string, err error) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.restartFastLocked()
	if IsCensusSnapshotUnavailable(err) {
		if t.outages < ^uint64(0) {
			t.outages++
		}
		t.recordIssue(site+"_unavailable", err.Error())
		return true
	}
	t.unknown = true
	t.recordIssue(site+"_error", err.Error())
	return false
}

// identityAnomaly requires t.mu. PID reuse/missing identity never authorizes
// replacing the retained birth, signalling a replacement, or later recovery.
func (t *observedCommand) identityAnomaly(site string, row, retained ProcessIdentity) {
	t.restartFastLocked()
	kind := "birth_mismatch"
	if row.PID <= 1 {
		kind = "invalid_pid"
	} else if row.Birth == "" {
		kind = "missing_birth"
	}
	t.unknown = true
	t.recordIssue(site+"_"+kind, fmt.Sprintf("pid=%d birth=%q retained_birth=%q", row.PID, boundedProcessText(row.Birth, 64), boundedProcessText(retained.Birth, 64)))
}

func (t *observedCommand) diagnosticReason(prefix string, drained bool, initial *InitialSampleDiagnostic, post ...*CensusSampleDiagnostic) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if drained && t.outages > 0 {
		prefix = "process census recovered"
	}
	// A survivor's birth string may be supplied by a probe. Bound it before
	// appending the mandatory count, so it cannot crowd that count out.
	reason := boundedProcessText(prefix, 128)
	if reason == "" && drained && len(t.issues) > 0 {
		reason = "process census complete"
	}
	if t.outages > 0 {
		reason += fmt.Sprintf("; outages=%d", t.outages)
	}
	keys := make([]string, 0, len(t.issues))
	for key := range t.issues {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		reason += fmt.Sprintf("; %s=%d", key, t.issues[key].count)
	}
	var last *CensusSampleDiagnostic
	if len(post) > 0 {
		last = post[0]
	}
	suffix := sampleReasonSuffix(processReasonLimit-len(reason), initial, last)
	// Put all classification/count summaries ahead of optional first causes.
	for _, key := range keys {
		reason += "; " + key + ": " + t.issues[key].detail
	}
	return boundedProcessText(reason, processReasonLimit-len(suffix)) + suffix
}

func sampleReasonSuffix(budget int, initial, post *CensusSampleDiagnostic) string {
	var initialFull, initialShort, postFull, postShort string
	if initial != nil {
		initialFull = initial.compactSite("initial")
		initialShort = initial.short("initial")
	}
	if post != nil {
		postFull = post.compactSite("post_join")
		postShort = post.short("post_join")
	}
	for _, candidate := range []string{initialFull + postFull, initialShort + postShort, postShort, initialShort} {
		if candidate != "" && len(candidate) <= budget {
			return candidate
		}
	}
	return ""
}
