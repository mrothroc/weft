package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestNonSuccessResultObservation(t *testing.T) {
	for _, kind := range []TerminalReportKind{TerminalReportFail, TerminalReportEscalate} {
		for _, fault := range []string{"clean", "dirty", "wrong-lease", "detached", "missing-ref", "wrong-common", "cancelled"} {
			t.Run(string(kind)+"/"+fault, func(t *testing.T) {
				p, ws := resultFixture(t)
				managedCommit(t, ws.RootDir, "engine-result")
				head := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD")
				lease := managedTestLease().Ref
				switch fault {
				case "dirty":
					if err := os.WriteFile(filepath.Join(ws.RootDir, "dirty"), []byte("inspection"), 0600); err != nil {
						t.Fatal(err)
					}
				case "wrong-lease":
					lease.Generation = "foreign"
				case "detached":
					worktreeCharacterizationGit(t, ws.RootDir, "checkout", "--detach", "-q")
				case "missing-ref":
					worktreeCharacterizationGit(t, ws.RootDir, "update-ref", "-d", ws.ManagedIdentity.Branch)
				case "wrong-common":
					ws.ManagedIdentity.RepositoryCommonDir = t.TempDir()
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if fault == "cancelled" {
					cancel()
				}
				// Call the preparation seam used by both flat and workflow finalizers.
				started := time.Now()
				evidence, _ := captureWorkspaceResultEvidence(ctx, ws, lease, resultForNonSuccess)
				observed := withPreparedRunEvent(ctx, TerminalPayload{Kind: kind}, evidence)
				if time.Since(started) > 2*time.Second {
					t.Fatal("unbounded result observation")
				}
				capability := preparedRunEventFromContext(observed)
				valid := fault == "clean" || fault == "dirty"
				if capability.candidateObserved != valid {
					t.Fatalf("observation=%+v", capability)
				}
				if ws.ManagedIdentity.result != nil {
					t.Fatal("partial observation populated success cache")
				}
				if valid {
					if capability.candidate.HeadCommit != head || capability.candidateValidated {
						t.Fatal(capability)
					}
					if capability.candidateDirty != (fault == "dirty") {
						t.Fatal("dirty evidence lost")
					}
					if fault == "dirty" {
						if _, err := CaptureWorkspaceResult(t.Context(), ws, lease); err == nil {
							t.Fatal("dirty Complete accepted")
						}
					} else {
						if err := p.Cleanup(t.Context(), ws); err != nil {
							t.Fatal(err)
						}
						if got := worktreeCharacterizationGit(t, capability.candidate.RepositoryCommonDir, "rev-parse", capability.candidate.Branch); got != head {
							t.Fatal("retained head lost")
						}
					}
				} else if capability.candidate.HeadCommit != "" || capability.observationError == "" {
					t.Fatal("invalid head reported", capability)
				}
			})
		}
	}
}

func TestFinalizerObservesCommittedHeadBeforeReport(t *testing.T) {
	for _, kind := range []TerminalReportKind{TerminalReportFail, TerminalReportEscalate} {
		t.Run(string(kind), func(t *testing.T) {
			p, ws := resultFixture(t)
			managedCommit(t, ws.RootDir, "engine-result")
			head := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD")
			calls := 0
			inspect := func(ctx context.Context) error {
				calls++
				capability := preparedRunEventFromContext(ctx)
				if capability == nil || !capability.candidateObserved || capability.candidate.HeadCommit != head {
					t.Error("terminal did not freeze engine commit", capability)
				}
				return nil
			}
			source := &MockTaskSource{FailFn: func(ctx context.Context, _, reason string) error {
				if reason != "original cause" {
					t.Error(reason)
				}
				return inspect(ctx)
			}, EscalateFn: func(ctx context.Context, _ string, event EscalationEvent) error {
				if event.Reason != "original cause" {
					t.Error(event)
				}
				return inspect(ctx)
			}}
			lease := TaskLease{TaskID: ws.TaskID, LeaseToken: ws.ManagedIdentity.Lease.Token, LeaseGeneration: ws.ManagedIdentity.Lease.Generation}
			f := NewRunFinalizer(t.Context(), RunFinalizerConfig{Lease: lease, Source: source, Provisioner: p})
			f.SetWorkspace(ws)
			request := Finalization{Payload: TerminalPayload{Kind: kind, Reason: "original cause", Event: EscalationEvent{Reason: "original cause"}}}
			if err := f.Finalize(t.Context(), request); err != nil {
				t.Fatal(err)
			}
			if calls != 1 {
				t.Fatal("duplicate terminal", calls)
			}
		})
	}
}

func TestFailureDiagnosticBoundsAndCause(t *testing.T) {
	cause := errors.New("source failure")
	e := &ExecutionFailureError{Reason: "NATIVE_OUTPUT_INVALID", Message: strings.Repeat("界", 2000), Err: cause}
	d := e.Diagnostic()
	if !errors.Is(e, cause) || !d.MessageTruncated || len(d.Message) > FailureMessageLimit || !utf8.ValidString(d.Message) {
		t.Fatal(d)
	}
	message, truncated := NormalizeFailureMessage("short detail")
	if message != "short detail" || truncated {
		t.Fatal(message, truncated)
	}
	message, _ = NormalizeFailureMessage("line\n\xff")
	if !utf8.ValidString(message) || strings.ContainsRune(message, '\n') {
		t.Fatal(message)
	}
}
