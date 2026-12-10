package plugin

import "fmt"

// ReviewOwnerDeclaresNoGateTypesError refuses boot with an empty selected
// review vocabulary. It does not assert that declared handlers are callable.
type ReviewOwnerDeclaresNoGateTypesError struct {
	Plugin string
}

func (e *ReviewOwnerDeclaresNoGateTypesError) Error() string {
	return fmt.Sprintf("plugin %q was selected as the review owner but declares no gate types (components.review.handles_gate_types is empty and legacy config.types supplies no gate types); declare handles_gate_types or exclude the plugin with plugins_disabled", e.Plugin)
}
