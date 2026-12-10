package processtest

import (
	"encoding/json"
	"os/exec"
	"testing"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/enrollmenttest"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// Only explicit heavy fixtures use this value. Legacy fixtures retain their
// original per-test process setup and serial scheduling.
type fixtureInputs struct{ runtimepath.Inputs }

func executionDiscoveryNames(t *testing.T, inputs fixtureInputs, root string) []string {
	t.Helper()
	self, err := cliartifact.CLIExecutable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), self, "-test.run=^TestExecutionDiscoveryChild$")
	inputs = fixtureEnvironment(inputs, "WEFT_TEST_DISCOVERY_CHILD", "1")
	inputs = fixtureEnvironment(inputs, "WEFT_TEST_DISCOVERY_ROOT", root)
	cmd.Env = inputs.Environ()
	cmd.Dir = root
	raw, err := cmd.Output()
	if err != nil {
		t.Fatalf("fixture discovery: %v", err)
	}
	var names []string
	if err := json.Unmarshal(raw, &names); err != nil {
		t.Fatalf("fixture discovery output: %v: %s", err, raw)
	}
	return names
}

func captureFixtureInputs() fixtureInputs {
	return fixtureInputs{enrollmenttest.CaptureInputs().Inputs}
}
func (i fixtureInputs) Clone() fixtureInputs {
	v := enrollmenttest.Inputs{Inputs: i.Inputs}
	return fixtureInputs{v.Clone().Inputs}
}
func (i fixtureInputs) Environ() []string { return (enrollmenttest.Inputs{Inputs: i.Inputs}).Environ() }
func (i fixtureInputs) Getenv(k string) string {
	return (enrollmenttest.Inputs{Inputs: i.Inputs}).Getenv(k)
}
func (i fixtureInputs) WithEnv(k string, v *string) fixtureInputs {
	return fixtureInputs{(enrollmenttest.Inputs{Inputs: i.Inputs}).WithEnv(k, v).Inputs}
}
func fixtureEnvironment(i fixtureInputs, k, v string) fixtureInputs {
	return fixtureInputs{enrollmenttest.WithEnvironment(enrollmenttest.Inputs{Inputs: i.Inputs}, k, v).Inputs}
}
