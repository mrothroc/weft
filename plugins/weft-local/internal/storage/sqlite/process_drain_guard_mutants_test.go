package sqlite

import (
	"strings"
	"testing"
)

func TestProcessDrainGuardRejectsBypasses(t *testing.T) {
	for _, tc := range []struct{ name, source, refusal string }{
		{"constant_sql", `package sqlite
const table = "worker_" + "process_holds"
const state = " SET " + "capacity_state='proven_drained'"
func reap() { db.Exec("UPDATE " + table + state) }`, "unproven retirement SQL"},
		{"reordered_assignment", `package sqlite
func reap() { db.Exec("UPDATE worker_process_holds SET observed_at=?, capacity_state='proven_drained'") }`, "unproven retirement SQL"},
		{"material_only", `package sqlite
func reap() { db.Exec("UPDATE worker_process_holds SET material_state='proven_drained'") }`, "unproven retirement SQL"},
		{"proof_only", `package sqlite
func reap() { db.Exec("UPDATE worker_process_holds SET retirement_proof_json=?") }`, "unproven retirement SQL"},
		{"pending_expiry", `package sqlite
func reap() { db.Exec("UPDATE worker_process_holds SET pending_census_id=NULL WHERE held_at<?") }`, "pending census reset"},
		{"eligibility_method_value", `package sqlite
func reap() { release := s.processHoldReleaseEligibility; release() }`, "release eligibility"},
		{"proof_function_value", `package sqlite
func reap() { proof := compareAndSwapProcessHoldProof; proof() }`, "proof decision"},
		{"timer_tmpdir_discard", `package sqlite
func reap() { port.DiscardTmpdirRecoveryHold() }`, "tmpdir recovery discard reference"},
		{"timer_tmpdir_handler", `package sqlite
func reap() { time.AfterFunc(delay, b.handleDiscardHeldTmpdirRecovery) }`, "operator handler wired"},
		{"reaper_custody_release", `package sqlite
func reap() { t.releaseOriginalGrantCustody() }`, "original-grant custody release"},
		{"reaper_mints_discard_lock_authority", `package sqlite
func reap() { context.WithValue(ctx, tmpdirDiscardLockKey{}, grant) }`, "tmpdir discard lock authority minted"},
		{"reaper_consults_discard_lock_authority", `package sqlite
func reap() { tmpdirDiscardLockAuthorized(ctx, q, want) }`, "tmpdir discard lock authority consulted"},
		{"inactive_clock_path", "//go:build never\n\npackage sqlite\nfunc reap() { time.AfterFunc(delay, s.handleReleaseHold) }", "operator handler wired"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			diagnostics := inspectProcessDrainGuard(t, "queue_reap.go", tc.source)
			if !strings.Contains(strings.Join(diagnostics, "\n"), tc.refusal) {
				t.Fatalf("guard missed %s: %v", tc.refusal, diagnostics)
			}
		})
	}
}

func TestProcessDrainGuardAllowsCanonicalControl(t *testing.T) {
	source := `package sqlite
func compareAndSwapProcessHoldProof() { db.Exec("UPDATE worker_process_holds SET capacity_state='proven_drained' WHERE hold_id=? AND hold_revision=? AND capacity_state='held'") }
func SettleInitialProcessLossProof() { compareAndSwapProcessHoldProof() }
`
	if diagnostics := inspectProcessDrainGuard(t, "queue_process_hold_release.go", source); len(diagnostics) != 0 {
		t.Fatal("canonical proof owner refused", diagnostics)
	}
}

func TestProcessDrainGuardAllowsResolutionEntries(t *testing.T) {
	for _, tc := range []struct{ file, source string }{
		{"bridge_daemon_worker_release_hold.go", `package sqlite
func handleReleaseHold() { port.ReleaseProcessHold() }`},
		{"queue_process_hold_release.go", `package sqlite
func ReleaseProcessHold() { t.processHoldReleaseEligibility(); db.Exec("UPDATE worker_process_holds SET capacity_state='operator_released_unproven', pending_census_id=NULL") }
func SettleInitialProcessLossProof() { compareAndSwapProcessHoldProof() }
func compareAndSwapProcessHoldProof() { db.Exec("UPDATE worker_process_holds SET capacity_state='proven_drained', material_state='proven_drained', retirement_proof_json=?") }`},
		{"queue_process_recovery.go", `package sqlite
func ApplyProcessRecovery() { t.processHoldReleaseEligibility(); compareAndSwapProcessHoldProof(); db.Exec("UPDATE worker_process_holds SET pending_census_id=NULL, hold_revision=hold_revision+1") }`},
		{"bridge_daemon_worker_process_recovery.go", `package sqlite
func handleProcessRecoveryApply() { port.ApplyProcessRecovery() }`},
		{"bridge_daemon_worker.go", `package sqlite
func RegisterDaemonWorkerHandlers() { register(b.handleReleaseHold); register(b.handleProcessRecoveryApply); register(b.handleDiscardHeldTmpdirRecovery) }`},
		{"bridge_daemon_workspace_recovery_discard.go", `package sqlite
func handleDiscardHeldTmpdirRecovery() { port.DiscardTmpdirRecoveryHold() }`},
		{"queue_tmpdir_discard.go", `package sqlite
func releaseDiscardedTmpdirCustody() { t.releaseOriginalGrantCustody() }`},
		{"queue_process_hold_release.go", `package sqlite
func processHoldReleaseEligibility() { t.releaseOriginalGrantCustody() }`},
		{"queue_tmpdir_discard.go", `package sqlite
func releaseDiscardedTmpdirCustody() { context.WithValue(ctx, tmpdirDiscardLockKey{}, grant) }
func tmpdirDiscardLockAuthorized() { ctx.Value(tmpdirDiscardLockKey{}) }`},
		{"task_completion_lock.go", `package sqlite
func RetireCompletionLock() { tmpdirDiscardLockAuthorized(ctx, q, want) }`},
	} {
		if diagnostics := inspectProcessDrainGuard(t, tc.file, tc.source); len(diagnostics) != 0 {
			t.Errorf("authorized entry %s refused: %v", tc.file, diagnostics)
		}
	}
}
