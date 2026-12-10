package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
)

func invalidateFlatProbeRecord(t *testing.T, ws *Workspace, fault string) {
	t.Helper()
	path := filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName)
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// #nosec G703 -- Restore only the record in this test-owned managed allocation.
		if err := os.WriteFile(path, original, 0600); err != nil {
			t.Error(err)
		}
	})
	if fault == "missing_record" {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		return
	}
	record, err := readWorktreeRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	record.LeaseGeneration = "different-acquisition"
	if err := writeWorktreeRecord(path, *record); err != nil {
		t.Fatal(err)
	}
}

func TestRunnerRuntimeFlatWorkspaceReadiness(t *testing.T) {
	for _, fault := range []string{"invalid_success_nil", "wrong_root", "missing_record", "acquisition_mismatch", "revision", "transient", "healthy"} {
		t.Run(fault, func(t *testing.T) {
			lease, p, source, _ := newFlatManagedProbe(t)
			if fault != "revision" && fault != "transient" && fault != "healthy" {
				p.afterProvision = func(ws *Workspace) *Workspace {
					returned := ws
					switch fault {
					case "invalid_success_nil":
						returned = nil
					case "wrong_root":
						copy := *ws
						copy.RootDir = t.TempDir()
						returned = &copy
					default:
						invalidateFlatProbeRecord(t, ws, fault)
					}
					if err := ValidateWorkspaceReadiness(t.Context(), returned, ProvisionOptsFromLease(lease).Lease, true); err == nil {
						t.Fatal("readiness fixture did not violate shared helper contract")
					}
					return returned
				}
			}
			engine := &flatProbeEngine{run: func(ws *Workspace, call int) (gate.StageOutput, error) {
				// Count first, accept even a nil pointer, and terminate safely on entry.
				if fault == "healthy" {
					return gate.StageOutput{Data: "healthy"}, nil
				}
				if call == 1 && fault == "revision" {
					return gate.StageOutput{Data: "first attempt"}, nil
				}
				if call == 1 && fault == "transient" {
					invalidateFlatProbeRecord(t, ws, "missing_record")
					return gate.StageOutput{}, errors.New("529 overloaded")
				}
				return gate.StageOutput{}, context.Canceled
			}}
			gates := flatProbeGates{run: func() (*gate.RunResult, error) {
				if fault == "revision" {
					invalidateFlatProbeRecord(t, p.allocated, "missing_record")
					return &gate.RunResult{Accepted: false, Violations: []gate.Violation{{Description: "fixture revision"}}}, nil
				}
				return flatProbeAccept()
			}}
			rt := NewRunnerRuntime(lease, p, engine, gates, source)
			rt.retryWaitFunc = func(context.Context, time.Duration) error { return nil }
			err := rt.Run(withEffectFixtureGrant(t.Context(), lease))
			if fault == "healthy" {
				if err != nil || engine.calls != 1 || len(source.results) != 1 {
					t.Fatalf("healthy managed execution failed: engine=%d completes=%d err=%v", engine.calls, len(source.results), err)
				}
				return
			}
			want := 0
			if fault == "revision" || fault == "transient" {
				want = 1
			}
			if engine.calls != want {
				t.Errorf("flat engine entered before workspace readiness (%s): calls=%d want=%d err=%v", fault, engine.calls, want, err)
			}
			if len(source.results) != 0 {
				t.Errorf("invalid workspace admitted Complete: %d", len(source.results))
			}
			var workspace *WorkspaceProvisionError
			var recovery *WorkspaceResultRecoveryError
			if !errors.As(err, &workspace) && !errors.As(err, &recovery) {
				t.Errorf("workspace readiness lacked shared typed classification (%s): %T %v", fault, err, err)
			}
			if rt.revisionBudget.Used() != 0 {
				t.Errorf("invalid readiness spent revision allowance: used=%d", rt.revisionBudget.Used())
			}
		})
	}
}
