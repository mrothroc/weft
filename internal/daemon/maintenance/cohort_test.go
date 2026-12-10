package maintenance

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/procidentity"
)

func cohortFixture(t *testing.T) (*Registry, Interest, Intent) {
	t.Helper()
	r, err := NewRegistry(filepath.Join(t.TempDir(), "control"))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	interest := Interest{Root: root, Sources: []string{"source"}}
	return r, interest, Intent{ID: "plan", Digest: "digest", Interests: []Interest{interest}}
}
func publishCohortIntent(t *testing.T, r *Registry, i Intent) *IntentLock {
	t.Helper()
	l, err := r.Acquire(t.Context(), i)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := l.Close(); err != nil {
			t.Error(err)
		}
	})
	if err = l.Publish(t.Context()); err != nil {
		t.Fatal(err)
	}
	return l
}
func requireCohortRefusal(t *testing.T, err error) {
	t.Helper()
	var refusal *Refusal
	if !errors.As(err, &refusal) {
		t.Fatalf("expected typed cohort refusal, got %v", err)
	}
}
func TestM0IntentBeforeAnyBegin(t *testing.T) {
	r, _, i := cohortFixture(t)
	l, err := r.Acquire(t.Context(), i)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	requireCohortRefusal(t, l.CheckQuiescent(t.Context(), Census{Complete: true}))
	if err = l.Publish(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err = l.CheckQuiescent(t.Context(), Census{Complete: true}); err != nil {
		t.Fatal(err)
	}
	// Reopening preserves the whole intent, rather than an in-memory ready flag.
	again, err := NewRegistry(r.directory)
	if err != nil {
		t.Fatal(err)
	}
	_, err = again.Enroll(t.Context(), i.Interests[0], "request", false, "")
	requireCohortRefusal(t, err)
}
func TestM0CohortStartupInterlock(t *testing.T) {
	r, interest, i := cohortFixture(t)
	lease, err := r.Enroll(t.Context(), interest, "request", false, "")
	if err != nil {
		t.Fatal(err)
	}
	identity, err := procidentity.Probe(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if !lease.record.Identity.Matches(identity) {
		t.Fatal("cohort did not capture actual process birth")
	}
	lock := publishCohortIntent(t, r, i)
	_, err = r.Enroll(t.Context(), interest, "request", false, "")
	requireCohortRefusal(t, err)
	requireCohortRefusal(t, lock.CheckQuiescent(t.Context(), Census{Complete: true}))
	unrelated := Interest{Root: t.TempDir(), Sources: []string{"other-source"}}
	if _, err = r.Enroll(t.Context(), unrelated, "request", false, ""); err != nil {
		t.Fatal("unrelated classified root refused", err)
	}
}
func TestM0PreEnrollmentBeforeFilesystemEffect(t *testing.T) {
	r, interest, i := cohortFixture(t)
	publishCohortIntent(t, r, i)
	target := filepath.Join(t.TempDir(), "must-not-exist")
	err := r.WithStart(t.Context(), interest, "request", func(context.Context) error { return os.Mkdir(target, 0700) })
	requireCohortRefusal(t, err)
	if _, err = os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("filesystem effect preceded admission", err)
	}
}
func TestM0PendingChildAndDynamicRootEnrollment(t *testing.T) {
	r, interest, i := cohortFixture(t)
	parent, err := r.Enroll(t.Context(), interest, "starter", true, "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = parent.Enter(t.Context(), interest)
	requireCohortRefusal(t, err)
	child, err := r.Enroll(t.Context(), interest, "worker", false, parent.record.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = parent.HandOff(t.Context(), child.record.ID); err != nil {
		t.Fatal(err)
	}
	publishCohortIntent(t, r, i)
	_, err = child.Enter(t.Context(), interest)
	requireCohortRefusal(t, err)
	other := Interest{Root: t.TempDir(), Sources: []string{"other-source"}}
	independent, err := r.Enroll(t.Context(), other, "connection", false, "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = independent.Enter(t.Context(), interest)
	requireCohortRefusal(t, err)
}
func TestM0LateCallerAfterClose(t *testing.T) {
	r, interest, _ := cohortFixture(t)
	lease, err := r.Enroll(t.Context(), interest, "request", false, "")
	if err != nil {
		t.Fatal(err)
	}
	done, err := lease.Enter(t.Context(), interest)
	if err != nil {
		t.Fatal(err)
	}
	if err = lease.CloseIntake(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, err = lease.Enter(t.Context(), interest)
	requireCohortRefusal(t, err)
	canceled, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err = lease.Wait(canceled); err == nil {
		t.Fatal("in-flight operation was presumed joined")
	}
	if err = done(); err != nil {
		t.Fatal(err)
	}
	if err = lease.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
}
func TestM0IncompleteCensusRefuses(t *testing.T) {
	r, _, i := cohortFixture(t)
	l := publishCohortIntent(t, r, i)
	requireCohortRefusal(t, l.CheckQuiescent(t.Context(), Census{}))
	requireCohortRefusal(t, l.CheckQuiescent(t.Context(), Census{Complete: true, Unknown: []string{"unclassified-open-handle"}}))
	if err := l.CheckQuiescent(t.Context(), Census{Complete: true}); err != nil {
		t.Fatal(err)
	}
}
func TestM0UnprovenDrainRefuses(t *testing.T) {
	r, _, i := cohortFixture(t)
	l := publishCohortIntent(t, r, i)
	requireCohortRefusal(t, l.CheckQuiescent(t.Context(), Census{Complete: true, Processes: []execproc.ProcessEvidence{{Joined: true, DrainKnown: false}}}))
	if err := l.CheckQuiescent(t.Context(), Census{Complete: true, Processes: []execproc.ProcessEvidence{{NotStarted: true, DrainKnown: true}}}); err != nil {
		t.Fatal(err)
	}
}
