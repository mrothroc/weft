// Package runfailure classifies neutral runtime failures independently of settlement.
package runfailure

import (
	"context"
	"os/exec"
	"syscall"
)

// Class is a neutral cause classification.
type Class string

const (
	Unknown       Class = "unknown"
	Transient     Class = "transient"
	Deterministic Class = "deterministic"
)

// Reason is a neutral diagnostic value, not a protocol error code.
type Reason string

const (
	LaunchContextCancelled         Reason = "LAUNCH_CONTEXT_CANCELLED"
	ResourceTemporarilyUnavailable Reason = "RESOURCE_TEMPORARILY_UNAVAILABLE"
	StartExecutableNotFound        Reason = "START_EXECUTABLE_NOT_FOUND"
	StartPermissionDenied          Reason = "START_PERMISSION_DENIED"
	StartConfigurationInvalid      Reason = "START_CONFIGURATION_INVALID"
	UnclassifiedFailure            Reason = "UNCLASSIFIED_FAILURE"
)

// Facts captures the cause and the independent authority/cancellation winners.
type Facts struct {
	Err       error
	ParentErr error
	LeaseErr  error
}

// Classify inspects every leaf, including joined causes. Unknown leaves and
// excessive/cyclic trees fail closed. A class describes a cause, not retry policy.
func Classify(f Facts) (Class, Reason) {
	if f.Err == nil || f.ParentErr != nil || f.LeaseErr != nil {
		return Unknown, UnclassifiedFailure
	}
	var nodes int
	var unknown bool
	var permanent, transient Reason
	var walk func(error)
	walk = func(err error) {
		if err == nil || unknown {
			return
		}
		nodes++
		if nodes > 256 {
			unknown = true
			return
		}
		switch wrapped := err.(type) {
		case interface{ Unwrap() []error }:
			children := wrapped.Unwrap()
			if len(children) == 0 {
				unknown = true
			}
			for _, child := range children {
				walk(child)
			}
			return
		case interface{ Unwrap() error }:
			child := wrapped.Unwrap()
			if child == nil {
				unknown = true
			}
			walk(child)
			return
		}
		var reason Reason
		switch err {
		case context.Canceled, context.DeadlineExceeded:
			// With live parent/lease facts, either means the launch context
			// ended. A deadline is not evidence of resource shortage.
			transient = LaunchContextCancelled
			return
		case syscall.EAGAIN:
			if transient == "" {
				transient = ResourceTemporarilyUnavailable
			}
			return
		case syscall.ENOENT, exec.ErrNotFound:
			reason = StartExecutableNotFound
		case syscall.EACCES, syscall.EPERM:
			reason = StartPermissionDenied
		case syscall.ENOEXEC, syscall.EINVAL:
			reason = StartConfigurationInvalid
		default:
			// Temporary/Timeout traits alone do not identify a resource limit.
			// Only the concrete EAGAIN leaf above provides that evidence.
			unknown = true
			return
		}
		if permanent != "" && permanent != reason {
			unknown = true
		}
		permanent = reason
	}
	walk(f.Err)
	if unknown {
		return Unknown, UnclassifiedFailure
	}
	if permanent != "" {
		return Deterministic, permanent
	}
	if transient != "" {
		return Transient, transient
	}
	return Unknown, UnclassifiedFailure
}
