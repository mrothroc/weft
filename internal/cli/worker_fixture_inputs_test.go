package cli

import "wefthq.dev/weft/internal/worker/runtimepath"

// Fixture overrides use the shared immutable environment owner, never os.Setenv.
func workerInputEnvironment(inputs *runtimepath.ProcessInputs, key, value string) {
	inputs.Paths = fixtureEnvironment(fixtureInputs{inputs.Paths}, key, value).Inputs
}
