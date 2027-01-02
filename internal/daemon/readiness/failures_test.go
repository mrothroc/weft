package readiness

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

func TestProbeRejectsAmbiguousInquiry(t *testing.T) {
	f := setup(t)
	entry := daemonproto.PrerequisiteEvidence{DeliveredCommit: f.a, Subject: f.params.Subject}
	entry.Subject.ID = "other"
	for _, entries := range [][]daemonproto.PrerequisiteEvidence{nil, {entry, entry}, {entry}} {
		reply := daemonproto.ReconcilePrerequisitesResult{ReconcilePrerequisitesParams: f.params, Prerequisites: entries}
		if len(entries) == 1 {
			reply.Revision = "different"
		}
		raw, err := json.Marshal(reply)
		if err != nil {
			t.Fatal(err)
		}
		got := f.Check(t.Context(), f.params, raw)
		if got.Verdict != IntegrationUnproven || got.Proof != nil || len(f.calls) > 0 {
			t.Fatal(got, f.calls)
		}
	}
}

func TestProbeIncompleteAndMixedEvidence(t *testing.T) {
	f := setup(t)
	run := f.run
	// The first head is a genuine negative. A later failed predicate wins.
	f.run = func(ctx context.Context, s execproc.Spec) execproc.Result {
		if slices.Contains(s.Args, "merge-base") && slices.Contains(s.Args, f.a) {
			return execproc.Result{Class: execproc.ExitError, ExitCode: 128, StderrComplete: true}
		}
		return run(ctx, s)
	}
	if got := f.check(t, IntegrationUnproven, f.d, f.a); got.Reason != "ancestry" {
		t.Fatal(got)
	}
	f.run = run
	// Remove a parent from the retained side branch only. The default
	// branch fetch cannot restore it, and the delivered commit still exists.
	git(t, f.Clone, "switch", "-q", "delivery")
	git(t, f.Clone, "commit", "--allow-empty", "-qm", "child")
	child := git(t, f.Clone, "rev-parse", "HEAD")
	git(t, f.Clone, "switch", "-q", "trunk")
	if err := os.Remove(filepath.Join(f.Clone, ".git", "objects", f.d[:2], f.d[2:])); err != nil {
		t.Fatal(err)
	}
	if got := f.check(t, IntegrationUnproven, child); got.Reason != "history" {
		t.Fatal(got)
	}
}

func TestProbeUnsafeCheckout(t *testing.T) {
	f := setup(t)
	file := filepath.Join(f.Clone, "local")
	if err := os.WriteFile(file, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	f.check(t, IntegrationUnproven, f.a)
	if content, err := os.ReadFile(file); err != nil || string(content) != "keep" || slices.Contains(f.calls, "fetch") {
		t.Fatal(err, f.calls)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	git(t, f.Clone, "switch", "--detach", f.a)
	f.check(t, IntegrationUnproven, f.a)
	if slices.Contains(f.calls, "fetch") {
		t.Fatal(f.calls)
	}
	git(t, f.Clone, "switch", "trunk")
	git(t, f.Clone, "merge", "--ff-only", f.d)
	f.check(t, IntegrationUnproven, f.a)
	if git(t, f.Clone, "rev-parse", "HEAD") != f.d {
		t.Fatal("diverged clone moved")
	}
	f.locks(t, true)
}

func TestProbeGuardFailures(t *testing.T) {
	f := setup(t)
	held, err := lock(f.Mirror)
	if err != nil {
		t.Fatal(err)
	}
	f.check(t, IntegrationUnproven, f.a)
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	f.locks(t, true)
	f.AcquireRunGuard = nil
	f.check(t, IntegrationUnproven, f.a)
	if slices.Contains(f.calls, "fetch") {
		t.Fatal(f.calls)
	}
	f.AcquireRunGuard = func(_ context.Context, clone string) (RunGuard, error) {
		return RunGuard{Clone: clone, Drained: true, Release: func() error { return errors.New("release failed") }}, nil
	}
	f.check(t, IntegrationUnproven, f.a)
	if !slices.Contains(f.calls, "merge") || slices.Contains(f.calls, "merge-base") {
		t.Fatal(f.calls)
	}
	f.locks(t, true)
}
