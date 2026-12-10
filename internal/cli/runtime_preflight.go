package cli

import (
	"context"

	"wefthq.dev/weft/internal/worker/runtimepath"
)

// validateStartupRuntime is a pure location check. It must precede enrollment,
// whose directory creation belongs to the runtime writer owner.
func validateStartupRuntime(inputs runtimepath.Inputs) error {
	return runtimepath.ValidateCurrentForProject(context.Background(), inputs)
}
