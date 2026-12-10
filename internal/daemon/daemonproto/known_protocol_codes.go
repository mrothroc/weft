package daemonproto

import (
	"slices"

	publicproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

// IsKnownProtocolCode checks the closed host vocabulary before a provider-supplied
// code is rendered in a redacted diagnostic. Unknown extensions stay opaque.
func IsKnownProtocolCode(code string) bool {
	return slices.Contains([]string{
		transport.ProtocolCodeNotFound,
		transport.ProtocolCodeConflict,
		transport.ProtocolCodeInvalid,
		transport.ProtocolCodeUnauthorized,
		transport.ProtocolCodeForbidden,
		transport.ProtocolCodeInternal,
		transport.ProtocolCodePluginCrashed,
		transport.ProtocolCodeTimeout,
		transport.ProtocolCodeFrameTooLarge,
		transport.ProtocolCodeInvalidMessage,
		transport.ProtocolCodeInvalidRequest,
		transport.ProtocolCodeInternalFallback,
		// Keep the public declaration explicit: public response decoding emits it.
		publicproto.CodeInternal,
		publicproto.CodeWorkflowStartDeclined,
		publicproto.CodeWorkflowStartNotImplemented,
		publicproto.CodeWorkflowStartUnavailable,
		publicproto.CodeWorkflowStartTaskNotFound,
		publicproto.CodeCompletionEvidenceUnsupported,
		CodeNotFound,
		CodeUnauthorized,
		CodeInternal,
		CodeReportRefused,
		CodeReportUnavailable,
		CodeStorageInitFailed,
		CodeNoTasks,
		CodeNoTask,
		CodeQueueEmpty,
		CodeNotRegistered,
		CodeUnhealthy,
		publicproto.CodeLeaseLost,
		publicproto.CodeLeaseExpired,
		publicproto.CodeLeaseNotFound,
		CodeNoWork,
		CodeLeaseConflict,
		CodeUnknownPrecondition,
		publicproto.CodeLeasePreparationFailed,
		publicproto.CodeLeaseOutcomeUnknown,
		publicproto.CodeInvalidParams,
		publicproto.CodeRenewalTransient,
		publicproto.CodeLossReportUnavailable,
		publicproto.CodePlacementUnregistered,
		publicproto.CodePlacementProviderDisabled,
		publicproto.CodePlacementProviderRefused,
		publicproto.CodePlacementTaskOwnerMismatch,
		publicproto.CodePlacementWorkspaceExpired,
	}, code)
}
