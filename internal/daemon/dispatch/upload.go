package dispatch

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"wefthq.dev/weft/core/plugin/daemonproto"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/dispatchoptions"
)

const (
	// MaxWorkspaceUploadSize is the maximum allowed workspace tarball size (1 GiB).
	// Uploads exceeding this size are rejected before transfer. The active
	// workspace provider may enforce the same bound on its own transport.
	MaxWorkspaceUploadSize = 1 << 30
)

// ErrWorkspaceTooLarge is returned when a workspace tarball exceeds MaxWorkspaceUploadSize.
// The error message includes guidance on reducing workspace size.
var ErrWorkspaceTooLarge = errors.New("workspace tarball exceeds 1 GB limit; reduce size by adding exclusion patterns to .gitignore or using a more targeted project root")

// RetryableUploadError is implemented by workspace-upload errors that classify
// themselves for the host retry loop. The active workspace provider owns all
// transport-error knowledge (HTTP status, credential/destination refresh, etc.);
// the host stays provider-neutral and consults only this neutral signal.
//
// UploadRetry reports whether the failed upload should be retried and, if so,
// whether the retry should happen immediately (the provider refreshed a
// credential or destination so a fresh attempt may succeed at once) or after
// exponential backoff (a transient transport error).
type RetryableUploadError interface {
	error
	UploadRetry() (retry, immediate bool)
}

// retryableUploadError is the concrete RetryableUploadError the composition root
// builds (via NewRetryableUploadError) when translating a provider's neutral
// error code into the host retry classification.
type retryableUploadError struct {
	msg       string
	retry     bool
	immediate bool
}

func (e *retryableUploadError) Error() string { return e.msg }

func (e *retryableUploadError) UploadRetry() (retry, immediate bool) {
	return e.retry, e.immediate
}

// NewRetryableUploadError builds a workspace-upload error carrying the host
// retry classification. It is exported for composition-root adapters that
// translate a provider's neutral error code into this neutral contract.
func NewRetryableUploadError(msg string, retry, immediate bool) error {
	return &retryableUploadError{msg: msg, retry: retry, immediate: immediate}
}

// WorkspaceUploader stages the workspace as an execution artifact via the
// active workspace provider and returns an opaque artifact reference (URI +
// checksum). The provider owns archive creation, destination, and transport;
// defined here as an interface so weft-core has no import dependency on any
// provider or storage backend.
//
// Errors that should drive the host retry loop implement RetryableUploadError;
// an over-size workspace returns ErrWorkspaceTooLarge.
type WorkspaceUploader interface {
	Upload(ctx context.Context, taskID, projectRoot string) (*daemonproto.WorkspaceUploadResult, error)
}

// uploadReasonCarrier is implemented by workspace-upload errors that carry a
// bounded classification code. It keeps dispatch independent of the plugin
// package's concrete error type.
type uploadReasonCarrier interface {
	error
	UploadReason() string
}

// uploadReasonPattern bounds a rendered reason code to a neutral token. A code
// that does not match (a URL, a planted secret, an empty code) is unclassified.
var uploadReasonPattern = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

// safeUploadFailure keeps classification without rendering provider diagnostics.
func safeUploadFailure(err error) error {
	var restart interface{ DaemonRestartRequired() bool }
	if errors.As(err, &restart) && restart.DaemonRestartRequired() {
		return err
	}
	var protocol *transport.ProtocolError
	if errors.As(err, &protocol) {
		switch {
		case protocol.ErrorKind() == dispatchoptions.ErrorKind:
			reason, _ := protocol.Details["reason"].(string)
			return dispatchoptions.Refusal(reason)
		case protocol.ErrorCode() == transport.ProtocolCodeFrameTooLarge:
			return &transport.ProtocolError{Code: transport.ProtocolCodeFrameTooLarge, Message: "workspace upload frame exceeds the transport limit"}
		}
	}
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	}
	var carrier uploadReasonCarrier
	if errors.As(err, &carrier) && uploadReasonPattern.MatchString(carrier.UploadReason()) {
		return fmt.Errorf("reason=%s", carrier.UploadReason())
	}
	return errors.New("reason=unclassified")
}
