package plugin

import (
	"errors"
	"strconv"
	"strings"

	"wefthq.dev/weft/core/gate"
)

// NormalizeGateEvaluationError preserves host transport identities in the neutral
// classifier vocabulary. Raw HTTP artifacts are translated only in the host;
// core consumes semantic protocol codes and neutral evaluation reasons.
func NormalizeGateEvaluationError(err error) error {
	reason := ""
	switch {
	case errors.Is(err, ErrPluginEOF):
		reason = "plugin_disconnected"
	case errors.Is(err, ErrStartupTimeout), errors.Is(err, ErrHandshakeTimeout):
		reason = "startup_failure"
	}
	var coded interface{ ErrorCode() string }
	if reason == "" && errors.As(err, &coded) {
		code := coded.ErrorCode()
		switch code {
		case "HTTP_408":
			reason = "evaluation_deadline"
		case "HTTP_429":
			reason = "provider_busy"
		default:
			if strings.HasPrefix(code, "HTTP_") {
				status, parseErr := strconv.Atoi(strings.TrimPrefix(code, "HTTP_"))
				if parseErr == nil && status >= 500 && status <= 599 {
					reason = "provider_error"
				}
			}
		}
	}
	if reason != "" {
		return &gate.EvaluationError{Reason: reason, Err: err}
	}
	return err
}
