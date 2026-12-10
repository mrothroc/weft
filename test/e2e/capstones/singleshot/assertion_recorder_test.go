//go:build darwin || linux

package singleshot

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// assertionReporter is the reporting surface used by fixture assertions. Real
// scenarios pass *testing.T; negative controls pass a recording implementation.
type assertionReporter interface {
	Helper()
	Errorf(string, ...any)
	Fatalf(string, ...any)
	Logf(string, ...any)
}

// CLI helpers additionally need the invocation's cancellation context.
type assertionContext interface {
	assertionReporter
	Context() context.Context
}

type assertionHalt struct{}
type recordedAssertions struct {
	ctx      context.Context
	failures []string
	logs     []string
	fatal    bool
}

func (*recordedAssertions) Helper()                    {}
func (r *recordedAssertions) Context() context.Context { return r.ctx }
func (r *recordedAssertions) Errorf(format string, args ...any) {
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}
func (r *recordedAssertions) Logf(format string, args ...any) {
	r.logs = append(r.logs, fmt.Sprintf(format, args...))
}
func (r *recordedAssertions) Fatalf(format string, args ...any) {
	r.Errorf(format, args...)
	r.fatal = true
	panic(assertionHalt{})
}

// Only the recorder's sentinel is recovered. A panic in assertion logic or
// fixture setup must escape, rather than count as a successful rejection.
func recordAssertions(ctx context.Context, invoke func(*recordedAssertions)) (recorded *recordedAssertions) {
	recorded = &recordedAssertions{ctx: ctx}
	defer func() {
		if stopped := recover(); stopped != nil {
			if _, ok := stopped.(assertionHalt); !ok {
				panic(stopped)
			}
		}
	}()
	invoke(recorded)
	return recorded
}

func expectAssertionRejected(t *testing.T, diagnostic string, invoke func(*recordedAssertions)) {
	t.Helper()
	recorded := recordAssertions(t.Context(), invoke)
	if len(recorded.failures) == 0 {
		t.Fatalf("bad input accepted: expected rejection containing %q", diagnostic)
	}
	if !strings.Contains(strings.Join(recorded.failures, "\n"), diagnostic) {
		t.Fatalf("wrong rejection: expected %q; got %q", diagnostic, recorded.failures)
	}
	t.Logf("rejected with required diagnostic: %s", diagnostic)
}

func testAssertionRecorder(t *testing.T) {
	continued := false
	fatal := recordAssertions(t.Context(), func(r *recordedAssertions) { r.Fatalf("fatal %s", "probe"); continued = true })
	if continued || !fatal.fatal || len(fatal.failures) != 1 || fatal.failures[0] != "fatal probe" {
		t.Fatalf("Fatalf did not stop and record: %+v continued=%v", fatal, continued)
	}
	nonfatal := recordAssertions(t.Context(), func(r *recordedAssertions) { r.Logf("log only"); r.Errorf("error probe"); continued = true })
	if !continued || nonfatal.fatal || len(nonfatal.failures) != 1 || len(nonfatal.logs) != 1 {
		t.Fatalf("nonfatal reporting changed control flow: %+v", nonfatal)
	}
	defer func() {
		if got := recover(); got != "unexpected probe panic" {
			t.Fatalf("unexpected panic was swallowed or changed: %v", got)
		}
	}()
	recordAssertions(t.Context(), func(*recordedAssertions) { panic("unexpected probe panic") })
}
