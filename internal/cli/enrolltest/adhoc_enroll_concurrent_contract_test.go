//go:build unix

package enrolltest

import (
	"encoding/json"
	"errors"
	"syscall"
	"testing"
)

type enrollmentConcurrentResult struct {
	out, diag, cause []byte
	err              error
}

func TestAdhocEnrollConcurrentOutcomeContract(t *testing.T) {
	ok := enrollmentConcurrentResult{out: []byte(`{"issuer_id":"same","issuer_epoch":"epoch"}`)}
	refusal := func(kind string) enrollmentConcurrentResult {
		return enrollmentConcurrentResult{err: errors.New("exit 1"), diag: []byte(`{"error":{"details":{"error_kind":"` + kind + `"}}}`)}
	}
	busy := refusal("adhoc_enrollment_preparation_busy")
	protocol := enrollmentConcurrentCause{Type: "*transport.ProtocolError", Kind: "adhoc_enrollment_recovery_required"}
	receipt := func(state string) enrollmentConcurrentCause {
		return enrollmentConcurrentCause{Type: "*adhoclease.issuerRecoveryStateError", State: state, Children: []enrollmentConcurrentCause{protocol}}
	}
	continuity := func(errno syscall.Errno) enrollmentConcurrentCause {
		return enrollmentConcurrentCause{Type: "*adhoclease.continuityValidationError", Children: []enrollmentConcurrentCause{{Type: "*adhoclease.storeFailureContext", Children: []enrollmentConcurrentCause{{Type: "syscall.Errno", Errno: uint64(errno)}}}}}
	}
	join := func(a, b enrollmentConcurrentCause) enrollmentConcurrentCause {
		return enrollmentConcurrentCause{Type: "*errors.joinError", Joined: true, Children: []enrollmentConcurrentCause{a, b}}
	}
	recovery := func(n enrollmentConcurrentCause) enrollmentConcurrentResult {
		r := refusal("adhoc_enrollment_recovery_required")
		raw, err := json.Marshal(n)
		if err != nil {
			t.Fatal(err)
		}
		r.cause = append([]byte("typed-cause: "), raw...)
		return r
	}
	exact := recovery(join(protocol, join(receipt("ENROLLING"), continuity(syscall.ENOENT))))
	rollback := enrollmentConcurrentCause{Type: "*adhoclease.authorityRecoveryError", Children: []enrollmentConcurrentCause{{Type: "*transport.ProtocolError", Kind: "adhoc_reference_journal_rollback"}}}
	rollbackJoin := enrollmentConcurrentCause{Type: "*errors.joinError", Joined: true, Children: []enrollmentConcurrentCause{rollback}}
	rollbackContext := enrollmentConcurrentCause{Type: "*adhoclease.storeFailureContext", Children: []enrollmentConcurrentCause{rollbackJoin}}
	rollbackValidation := enrollmentConcurrentCause{Type: "*adhoclease.continuityValidationError", Children: []enrollmentConcurrentCause{rollbackContext}}
	publishing := recovery(join(protocol, join(receipt("ENROLLING"), rollbackValidation)))

	messageOnly := refusal("adhoc_enrollment_recovery_required")
	messageOnly.diag = []byte(`{"error":{"message":"ENROLLING before continuity lock: no such file or directory","details":{"error_kind":"adhoc_enrollment_recovery_required"}}}`)
	messageOnly.cause = []byte("issuerRecoveryStateError: ENROLLING\nstate: ENROLLING\ncontinuityValidationError: no such file or directory\nsyscall.Errno: no such file or directory\n")
	extraHard := recovery(join(join(receipt("ENROLLING"), continuity(syscall.ENOENT)), enrollmentConcurrentCause{Type: "*errors.errorString"}))
	wrongKind := refusal("adhoc_enrollment_unavailable")
	wrongKind.cause = exact.cause

	for _, tc := range []struct {
		name string
		a, b enrollmentConcurrentResult
		want bool
	}{
		{"success_filesystem_busy", ok, refusal("adhoc_enrollment_filesystem_busy"), false},
		{"filesystem_busy_success", refusal("adhoc_enrollment_filesystem_busy"), ok, false},
		{"both_filesystem_busy", refusal("adhoc_enrollment_filesystem_busy"), refusal("adhoc_enrollment_filesystem_busy"), false},
		{"both_success", ok, ok, true}, {"success_busy", ok, busy, false}, {"busy_success", busy, ok, false},
		{"both_busy", busy, busy, false}, {"invalid_argument", ok, refusal("adhoc_enrollment_invalid_argument"), false},
		{"generic_unavailable", ok, refusal("adhoc_enrollment_unavailable"), false},
		{"abandoned_or_live_unknown", ok, refusal("adhoc_enrollment_recovery_required"), false},
		{"both_recovery_failures", exact, exact, false},
		{"enrolling_continuity_rollback", ok, publishing, false},
		{"continuity_rollback_reversed", publishing, ok, false},
		{"both_publishing_refusals", publishing, publishing, false},
		{"both_recovery_variants", exact, publishing, false},
		{"rollback_without_enrolling", ok, recovery(join(protocol, rollbackValidation)), false},
		{"rollback_outside_continuity_validation", ok, recovery(join(receipt("ENROLLING"), rollbackContext)), false},
		{"rollback_extra_hard_cause", ok, recovery(join(join(receipt("ENROLLING"), rollbackValidation), enrollmentConcurrentCause{Type: "*errors.errorString"})), false},
		{"rollback_extra_hard_join_child", ok, recovery(join(receipt("ENROLLING"), enrollmentConcurrentCause{Type: "*adhoclease.continuityValidationError", Children: []enrollmentConcurrentCause{{Type: "*adhoclease.storeFailureContext", Children: []enrollmentConcurrentCause{join(rollback, enrollmentConcurrentCause{Type: "*errors.errorString"})}}}})), false},
		{"rollback_prepared", ok, recovery(join(receipt("PREPARED"), rollbackValidation)), false},
		{"rollback_message_only", ok, recovery(join(receipt("ENROLLING"), enrollmentConcurrentCause{Type: "*errors.errorString", Kind: "adhoc_reference_journal_rollback"})), false},

		{"recovery_inconsistent_witness", ok, recovery(join(receipt("inconsistent witness"), continuity(syscall.ENOENT))), false},
		{"recovery_enrolling_without_continuity_enoent", ok, recovery(receipt("ENROLLING")), false},
		{"recovery_enoent_without_enrolling", ok, recovery(continuity(syscall.ENOENT)), false},
		{"recovery_prepared", ok, recovery(join(receipt("PREPARED"), continuity(syscall.ENOENT))), false},
		{"recovery_message_only_enrolling", ok, messageOnly, false},
		{"recovery_wrong_errno", ok, recovery(join(receipt("ENROLLING"), continuity(syscall.EACCES))), false},
		{"recovery_enoent_outside_continuity_validation", ok, recovery(join(receipt("ENROLLING"), enrollmentConcurrentCause{Type: "syscall.Errno", Errno: uint64(syscall.ENOENT)})), false},
		{"recovery_extra_hard_cause", ok, extraHard, false},
		{"exact_causes_wrong_public_kind", ok, wrongKind, false},

		{"different_epoch", ok, enrollmentConcurrentResult{out: []byte(`{"issuer_id":"same","issuer_epoch":"different"}`)}, false},
		{"different_issuer", ok, enrollmentConcurrentResult{out: []byte(`{"issuer_id":"different","issuer_epoch":"epoch"}`)}, false},
		{"filesystem_busy_recovery", ok, enrollmentConcurrentResult{err: busy.err, diag: refusal("adhoc_enrollment_filesystem_busy").diag, cause: []byte("sqlite: 261")}, false},
		{"filesystem_kind_cannot_mask_missing_identity", ok, enrollmentConcurrentResult{err: busy.err, diag: refusal("adhoc_enrollment_filesystem_busy").diag, cause: []byte("admission identity not found")}, false},
		{"owner_busy_recovery", ok, enrollmentConcurrentResult{err: busy.err, diag: busy.diag, cause: []byte("sqlite: 261")}, false},
		{"genesis_261", ok, enrollmentConcurrentResult{err: busy.err, diag: refusal("adhoc_enrollment_missing").diag, cause: []byte("sqlite: 261")}, false},
		{"genesis_not_found", ok, enrollmentConcurrentResult{err: busy.err, diag: busy.diag, cause: []byte("admission identity not found")}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := checkConcurrentEnrollmentOutcome([]enrollmentConcurrentResult{tc.a, tc.b})
			if (err == nil) != tc.want {
				t.Fatalf("outcome allowed=%v want=%v err=%v", err == nil, tc.want, err)
			}
		})
	}
}
