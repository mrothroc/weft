//go:build !darwin

package procidentity

import (
	"context"
	"errors"
	"runtime"
	"testing"

	"wefthq.dev/weft/core/execproc"
)

func TestNativeCensusDiagnosticsAbsent(t *testing.T) {
	if _, ok := any(ExecutionProbe{}).(execproc.ProcessCensusDiagnosticProbe); ok {
		t.Fatal("non-Darwin native adapter exposes diagnostics")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := (ExecutionProbe{}).Census(ctx)
	want := ErrUnsupported
	if runtime.GOOS == "linux" {
		want = context.Canceled
	}
	if !errors.Is(err, want) {
		t.Fatalf("ordinary non-Darwin census changed: %v", err)
	}
}
