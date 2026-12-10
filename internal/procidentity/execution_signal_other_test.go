//go:build !linux && (!darwin || !arm64)

package procidentity

import (
	"errors"
	"testing"

	"wefthq.dev/weft/core/execproc"
)

func TestExecutionSignalUnsupported(t *testing.T) {
	err := executionSignaller(t).SignalOwned(t.Context(), execproc.ProcessIdentity{PID: 42, Birth: "fixture"})
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("unsupported platform tried signal: %v", err)
	}
}
