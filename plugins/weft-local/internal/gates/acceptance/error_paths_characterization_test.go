package acceptance

import (
	"context"
	"strings"
	"testing"
	"time"
)

// CHARACTERIZATION: gitstate.Inspect fails CLOSED (returns error) on git
// failure while AcceptanceCheckGate.Check fails OPEN (INFO finding, nil error).
// AcceptanceCheckGate also layers a per-git-call 30s timeout on top of the
// caller context. This per-caller divergence is locked as-is and adjudicated in
// task E3.
func TestCharacterization_AcceptanceCheckFailsOpenOnCanceledContext(t *testing.T) {
	root := gitFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	g := &AcceptanceCheckGate{}
	findings, err := g.Check(ctx, AcceptanceInput{Root: root})
	if err != nil {
		t.Fatalf("Check with canceled context returned error: %v", err)
	}
	if len(findings) != 1 {
		t.Fatalf("Check with canceled context returned %d findings, want 1: %+v", len(findings), findings)
	}
	f := findings[0]
	if f.Severity != "INFO" {
		t.Errorf("Severity = %q, want INFO", f.Severity)
	}
	if f.Category != "environment" {
		t.Errorf("Category = %q, want environment", f.Category)
	}
	if f.ActionClass != "HUMAN_DECISION" {
		t.Errorf("ActionClass = %q, want HUMAN_DECISION", f.ActionClass)
	}
	if !strings.Contains(f.Message, "unable to inspect workspace diff") {
		t.Errorf("Message = %q, want unable to inspect workspace diff", f.Message)
	}
	if !strings.Contains(f.Message, "skipping AC verification") {
		t.Errorf("Message = %q, want skipping AC verification", f.Message)
	}
}

func TestCharacterization_GitTimeoutIsThirtySeconds(t *testing.T) {
	if gitTimeout != 30*time.Second {
		t.Fatalf("gitTimeout = %v, want 30s", gitTimeout)
	}
}
