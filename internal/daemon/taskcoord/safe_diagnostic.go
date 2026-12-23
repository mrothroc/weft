package taskcoord

import (
	"context"
	"reflect"
	"strings"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

// safeDiagnostic retains classification/identity privately without exposing an
// original cause through Unwrap or ever invoking its Error/Format method.
type safeDiagnostic struct {
	message         string
	identities      []error
	restartRequired bool
	protocolKind    string
}

func (e *safeDiagnostic) Error() string               { return e.message }
func (e *safeDiagnostic) GoString() string            { return e.Error() }
func (e *safeDiagnostic) DaemonRestartRequired() bool { return e.restartRequired }
func (e *safeDiagnostic) As(target any) bool {
	if out, ok := target.(**transport.ProtocolError); ok && e.protocolKind != "" {
		*out = daemonproto.AdhocReferenceFailure(e.protocolKind)
		return true
	}
	return false
}
func (e *safeDiagnostic) Is(target error) bool {
	if target == nil || !reflect.TypeOf(target).Comparable() {
		return false
	}
	for _, original := range e.identities {
		if reflect.TypeOf(original).Comparable() && original == target {
			return true
		}
	}
	return false
}

func sanitizeDiagnostic(cause error) error {
	if cause == nil {
		return nil
	}
	if safe, ok := cause.(*safeDiagnostic); ok {
		return safe
	}
	result := &safeDiagnostic{message: "transport operation requires recovery"}
	pending := []error{cause}
	categories := make(map[string]bool)
	// A hard traversal bound also handles cyclic/custom unwrap implementations.
	for remaining := 64; remaining > 0 && len(pending) > 0; remaining-- {
		e := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if e == nil {
			continue
		}
		result.identities = append(result.identities, e)
		if safe, ok := e.(*safeDiagnostic); ok {
			if result.protocolKind == "" {
				result.protocolKind = safe.protocolKind
			}
			// Flatten previously sanitized private identities within this same
			// traversal bound. Never expose or recursively format their causes.
			n := min(len(safe.identities), remaining-1)
			result.identities = append(result.identities, safe.identities[:n]...)
			remaining -= n
		}
		// Our recovery wrapper derives its classification from its children.
		// Visit those children below rather than recursively invoking that method
		// on a possibly cyclic chain and escaping the shared traversal bound.
		if _, recovery := e.(*TaskBindingRecoveryError); !recovery {
			if classified, ok := e.(interface{ DaemonRestartRequired() bool }); ok && classified.DaemonRestartRequired() {
				result.restartRequired = true
			}
		}
		switch e {
		case context.Canceled:
			categories["context_canceled"] = true
		case context.DeadlineExceeded:
			categories["deadline_exceeded"] = true
		}
		if p, ok := e.(*transport.ProtocolError); ok && p != nil {
			kind := ""
			if sanitized, ok := daemonproto.RedactAdhocProviderError(p).(*transport.ProtocolError); ok && sanitized.ErrorKind() == p.ErrorKind() {
				kind = sanitized.ErrorKind()
				if result.protocolKind == "" {
					result.protocolKind = kind
				}
			}
			// Ad hoc refusals share CONFLICT, but provider unavailability is a
			// protocol failure rather than a conflict with another operation.
			if p.Code == transport.ProtocolCodeConflict && kind != "adhoc_reference_provider_unavailable" {
				categories["protocol_conflict"] = true
			} else {
				categories["protocol_failure"] = true
			}
		}
		switch e := e.(type) {
		case interface{ Unwrap() []error }:
			children := e.Unwrap()
			if len(children) > remaining {
				children = children[:remaining]
			}
			pending = append(pending, children...)
		case interface{ Unwrap() error }:
			pending = append(pending, e.Unwrap())
		}
	}
	var labels []string
	for _, label := range []string{"context_canceled", "deadline_exceeded", "protocol_conflict", "protocol_failure"} {
		if categories[label] {
			labels = append(labels, label)
		}
	}
	if result.protocolKind != "" {
		labels = append(labels, result.protocolKind)
	}
	if len(labels) > 0 {
		result.message += ": " + strings.Join(labels, ",")
	}
	return result
}
