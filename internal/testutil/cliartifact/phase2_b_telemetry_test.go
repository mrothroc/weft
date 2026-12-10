package cliartifact

import (
	"os/exec"
	"reflect"
	"testing"
	"wefthq.dev/weft/internal/testutil/gotestenv"
)

func testBAmbientTelemetry(t *testing.T) {
	calls := 0
	factory := func(...string) *exec.Cmd { calls++; return nil }
	env := []string{"HOME=owned", "GOCACHE=cache", "GOMODCACHE=modules", "GO_TELEMETRY_CHILD=wrong", "CUSTOM=value"}
	got := gotestenv.NoTelemetry(t, env, "", factory)
	want := []string{"HOME=owned", "GOCACHE=cache", "GOMODCACHE=modules", "CUSTOM=value", "GO_TELEMETRY_CHILD=2"}
	if calls != 0 || !reflect.DeepEqual(got, want) {
		t.Fatalf("ambient telemetry changed inputs or invoked factory: calls=%d got=%v", calls, got)
	}
}
