package plugin

import (
	"errors"
	"strings"
	"syscall"
)

// ErrTransportClosed is returned when a send is attempted on a closed
// transport. It is a generic transport-lifecycle sentinel (not tied to any
// specific transport implementation) so that IsPluginCrash can recognise a
// closed-transport condition as an unexpected plugin death.
var ErrTransportClosed = errors.New("transport is closed")

// ErrorCoder is implemented by errors that expose a stable machine-readable code.
type ErrorCoder interface {
	error
	ErrorCode() string
}

// IsPluginCrash reports whether err represents an unexpected plugin process crash.
func IsPluginCrash(err error) bool {
	if err == nil {
		return false
	}

	var coder ErrorCoder
	if errors.As(err, &coder) {
		return coder.ErrorCode() == "PLUGIN_CRASHED"
	}

	// Broken pipes and closed transports are the common low-level signals
	// that the plugin subprocess died before a protocol error could be sent.
	if errors.Is(err, syscall.EPIPE) || errors.Is(err, ErrTransportClosed) {
		return true
	}

	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "transport is closed") ||
		strings.Contains(msg, "plugin process exited unexpectedly")
}
