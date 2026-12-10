package admissionstore

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestLifecycleRecoveryLockChild(t *testing.T) {
	path := os.Getenv("WEFT_TEST_JOURNAL_LOCK")
	if path == "" {
		t.Skip("subprocess helper")
	}
	if e := New(path).WithOccurrenceEffectLock(t.Context(), Record{Scope: os.Getenv("WEFT_TEST_LOCK_SCOPE"), Key: os.Getenv("WEFT_TEST_LOCK_KEY")}, func() error {
		fmt.Println("locked")
		_, e := bufio.NewReader(os.Stdin).ReadByte()
		return e
	}); e != nil {
		t.Fatal(e)
	}
}
func TestRecoveryCommandRefusesLiveLifecycleOwner(t *testing.T) {
	s, r := journalFixture(t)
	if _, e := s.SealUnused(t.Context(), r); e != nil {
		t.Fatal(e)
	}
	if _, _, e := s.GrantEffect(t.Context(), r, 0, "abandon", json.RawMessage(`{}`)); e != nil {
		t.Fatal(e)
	}
	sel := RecoverySelector{Key: r.Key, RunID: r.Run.RunID}
	v, e := s.InspectRecovery(t.Context(), sel, "inspector")
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	// #nosec G702 -- This invokes the current test binary with a fixed helper selector.
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestLifecycleRecoveryLockChild$")
	child.Env = append(os.Environ(), "WEFT_TEST_JOURNAL_LOCK="+s.path, "WEFT_TEST_LOCK_SCOPE="+r.Scope, "WEFT_TEST_LOCK_KEY="+r.Key)
	out, e := child.StdoutPipe()
	if e != nil {
		t.Fatal(e)
	}
	input, e := child.StdinPipe()
	if e != nil {
		t.Fatal(e)
	}
	if e = child.Start(); e != nil {
		t.Fatal(e)
	}
	defer func() { _ = input.Close(); _ = child.Wait() }()
	scanner := bufio.NewScanner(out)
	if !scanner.Scan() || scanner.Text() != "locked" {
		t.Fatal("child failed to acquire lock")
	}
	if _, e = s.BeginRecovery(t.Context(), sel, "operator", v.Plan); !errors.Is(e, ErrEffectBusy) {
		t.Fatalf("live owner bypass: %v", e)
	}
	after, e := s.ReadSubmission(t.Context(), r)
	if e != nil || after.Generation != 0 {
		t.Fatal(after, e)
	}
}
func TestCompletedRecoveryGenerationBlocksStaleLifecycleEntry(t *testing.T) {
	s, r := journalFixture(t)
	if _, e := s.SealUnused(t.Context(), r); e != nil {
		t.Fatal(e)
	}
	effect, _, e := s.GrantEffect(t.Context(), r, 0, "abandon", json.RawMessage(`{}`))
	if e != nil {
		t.Fatal(e)
	}
	sel := RecoverySelector{Key: r.Key, RunID: r.Run.RunID}
	v, e := s.InspectRecovery(t.Context(), sel, "operator")
	if e != nil {
		t.Fatal(e)
	}
	v, e = s.BeginRecovery(t.Context(), sel, "operator", v.Plan)
	if e != nil {
		t.Fatal(e)
	}
	_, e = s.CompleteRecovery(t.Context(), sel, "operator", RecoveryEvidence{Version: 1, RecoveryID: v.Submission.RecoveryID, Generation: v.Submission.Generation, Plan: v.Plan, Reason: "confirmed no effect", Reference: "provider audit", ClientsStopped: true, RequestsDrained: true, Effects: map[string]RecoveryFact{"abandon": {ID: effect.ID, Digest: effect.Digest, Result: "not_applied"}}})
	if e != nil {
		t.Fatal(e)
	}
	entries := 0
	_ = s.WithOccurrenceEffectLock(t.Context(), r, func() error {
		_, own, e := s.GrantEffect(t.Context(), r, 0, "abandon", json.RawMessage(`{}`))
		if own {
			entries++
		}
		if !errors.Is(e, ErrRecovery) {
			t.Errorf("stale grant: %v", e)
		}
		return e
	})
	if entries != 0 {
		t.Fatal("stale lifecycle entry after recovery")
	}
	if _, own, e := s.GrantEffect(t.Context(), r, v.Submission.Generation, "abandon", json.RawMessage(`{}`)); e != nil || !own {
		t.Fatal("current generation cannot progress", own, e)
	}
}
