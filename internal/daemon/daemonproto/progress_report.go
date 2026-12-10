package daemonproto

import (
	"wefthq.dev/weft/core/plugin/daemonproto"

	"context"
	"errors"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
)

// EncodeProgressReportError carries the neutral acknowledgment class on stdio.
func EncodeProgressReportError(ctx context.Context, err error) error {
	normalized := executor.NormalizeProgressReportError(ctx, err)
	var report *executor.ProgressReportError
	if !errors.As(normalized, &report) {
		return normalized
	}
	code := CodeReportUnavailable
	if report.Outcome == executor.ProgressReportRefused {
		code = CodeReportRefused
	}
	return daemonproto.Error(code, normalized.Error())
}

// DecodeProgressReportError preserves protocol causes. Legacy INTERNAL and
// unknown failures are unavailable, never inferred refusals.
func DecodeProgressReportError(ctx context.Context, err error) error {
	var wire *transport.ProtocolError
	if errors.As(err, &wire) {
		switch wire.Code {
		case CodeReportRefused:
			return &executor.ProgressReportError{Outcome: executor.ProgressReportRefused, Err: err}
		case CodeReportUnavailable:
			return &executor.ProgressReportError{Outcome: executor.ProgressReportUnavailable, Err: err}
		}
	}
	return executor.NormalizeProgressReportError(ctx, err)
}
