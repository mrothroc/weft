//go:build unix

package pluginserver

import (
	"testing"

	"wefthq.dev/weft/core/executor"
)

func TestCoordFixtureEngineRequiresEnvironment(t *testing.T) {
	_, err := (&adhocPolicyEngine{}).Execute(t.Context(), executor.TaskLease{}, nil)
	if err == nil || err.Error() != "coordination engine explicit environment missing" {
		t.Fatalf("missing engine environment did not fail before process/workspace use: %v", err)
	}
}
