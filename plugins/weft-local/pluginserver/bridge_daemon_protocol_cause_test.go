package pluginserver

import (
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
)

// TestWorkerProtocolCauseMarkReceivedFromPluginForwards pins the non-nil
// wrapper contract: marking the wrapper records provenance on the embedded
// envelope, which the plugin host reads through errors.As.
func TestWorkerProtocolCauseMarkReceivedFromPluginForwards(t *testing.T) {
	t.Parallel()
	wire := &transport.ProtocolError{Code: "FAILED_PRECONDITION", Message: "task is not claimed"}
	wrapper := &workerProtocolCause{ProtocolError: wire}

	if wrapper.ReceivedFromPlugin() {
		t.Fatal("wrapper reported plugin origin before MarkReceivedFromPlugin")
	}
	wrapper.MarkReceivedFromPlugin()
	if !wrapper.ReceivedFromPlugin() {
		t.Error("wrapper ReceivedFromPlugin() = false after MarkReceivedFromPlugin")
	}
	if !wire.ReceivedFromPlugin() {
		t.Error("embedded *transport.ProtocolError did not record the marker")
	}
}
