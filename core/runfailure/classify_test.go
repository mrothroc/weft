package runfailure

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"syscall"
	"testing"
)

func TestClassifyStartFailure(t *testing.T) {
	for _, tc := range []struct {
		name   string
		facts  Facts
		class  Class
		reason Reason
	}{
		{"launch_cancelled", Facts{Err: context.Canceled}, Transient, "LAUNCH_CONTEXT_CANCELLED"},
		{"launch_deadline", Facts{Err: context.DeadlineExceeded}, Transient, "LAUNCH_CONTEXT_CANCELLED"},
		{"resource_limit", Facts{Err: syscall.EAGAIN}, Transient, "RESOURCE_TEMPORARILY_UNAVAILABLE"},
		{"missing_executable", Facts{Err: syscall.ENOENT}, Deterministic, "START_EXECUTABLE_NOT_FOUND"},
		{"exec_not_found", Facts{Err: exec.ErrNotFound}, Deterministic, "START_EXECUTABLE_NOT_FOUND"},
		{"permission", Facts{Err: syscall.EACCES}, Deterministic, "START_PERMISSION_DENIED"},
		{"operation_permission", Facts{Err: syscall.EPERM}, Deterministic, "START_PERMISSION_DENIED"},
		{"exec_format", Facts{Err: syscall.ENOEXEC}, Deterministic, "START_CONFIGURATION_INVALID"},
		{"invalid_configuration", Facts{Err: syscall.EINVAL}, Deterministic, "START_CONFIGURATION_INVALID"},
		{"unknown", Facts{Err: errors.New("HTTP 429 missing executable permission denied")}, Unknown, "UNCLASSIFIED_FAILURE"},
		{"parent_cancelled", Facts{Err: context.Canceled, ParentErr: context.Canceled}, Unknown, "UNCLASSIFIED_FAILURE"},
		{"lease_lost", Facts{Err: context.Canceled, LeaseErr: errors.New("lease lost")}, Unknown, "UNCLASSIFIED_FAILURE"},
		{"parent_deadline", Facts{Err: context.DeadlineExceeded, ParentErr: context.DeadlineExceeded}, Unknown, "UNCLASSIFIED_FAILURE"},
		{"lease_lost_deadline", Facts{Err: context.DeadlineExceeded, LeaseErr: errors.New("lease lost")}, Unknown, "UNCLASSIFIED_FAILURE"},
		{"temporary_timeout_is_not_resource_limit", Facts{Err: temporaryFailure{timeout: true}}, Unknown, "UNCLASSIFIED_FAILURE"},
		{"temporary_alone_is_not_resource_limit", Facts{Err: temporaryFailure{}}, Unknown, "UNCLASSIFIED_FAILURE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			class, reason := Classify(tc.facts)
			if class != tc.class || reason != tc.reason {
				t.Fatalf("classification=(%q,%q), want (%q,%q)", class, reason, tc.class, tc.reason)
			}
		})
	}
}

func TestClassifyWholeCauseTree(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		class  Class
		reason Reason
	}{
		{"wrapped_transient", fmt.Errorf("launch: %w", syscall.EAGAIN), Transient, "RESOURCE_TEMPORARILY_UNAVAILABLE"},
		{"wrapped_deadline", fmt.Errorf("launch: %w", context.DeadlineExceeded), Transient, "LAUNCH_CONTEXT_CANCELLED"},
		{"joined_deadline", errors.Join(context.DeadlineExceeded, syscall.EAGAIN), Transient, "LAUNCH_CONTEXT_CANCELLED"},
		{"joined_deadline_cancel", errors.Join(context.Canceled, context.DeadlineExceeded), Transient, "LAUNCH_CONTEXT_CANCELLED"},
		{"deadline_unknown_veto", errors.Join(context.DeadlineExceeded, errors.New("unrecognized")), Unknown, "UNCLASSIFIED_FAILURE"},
		{"deadline_deterministic_veto", errors.Join(context.DeadlineExceeded, syscall.EACCES), Deterministic, "START_PERMISSION_DENIED"},
		{"joined_transient", errors.Join(syscall.EAGAIN, fmt.Errorf("again: %w", syscall.EAGAIN)), Transient, "RESOURCE_TEMPORARILY_UNAVAILABLE"},
		{"deterministic_veto", errors.Join(context.Canceled, fmt.Errorf("exec: %w", syscall.EACCES)), Deterministic, "START_PERMISSION_DENIED"},
		{"unknown_veto", errors.Join(syscall.EAGAIN, errors.New("unrecognized")), Unknown, "UNCLASSIFIED_FAILURE"},
		{"unknown_cannot_hide_behind_deterministic", errors.Join(syscall.ENOENT, errors.New("unrecognized")), Unknown, "UNCLASSIFIED_FAILURE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			class, reason := Classify(Facts{Err: tc.err})
			if class != tc.class || reason != tc.reason {
				t.Fatalf("whole-tree classification=(%q,%q), want (%q,%q)", class, reason, tc.class, tc.reason)
			}
		})
	}
}

type temporaryFailure struct{ timeout bool }

func (temporaryFailure) Error() string   { return "temporary transport failure" }
func (temporaryFailure) Temporary() bool { return true }
func (e temporaryFailure) Timeout() bool { return e.timeout }
