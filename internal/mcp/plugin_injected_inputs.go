package mcp

type injectedArgumentPolicy interface {
	AcceptsInjectedArgument(action, name string) bool
}

// AcceptsInjectedArgument reports whether the plugin opted in to host-added
// request context for this action and argument. A schema without a declaration
// receives no host-injected arguments.
func (t *PluginProxyTool) AcceptsInjectedArgument(action, name string) bool {
	actions, ok := t.schema["x-weft-injected-inputs"].(map[string]any)
	if !ok {
		return false
	}
	inputs, ok := actions[action].(map[string]any)
	if !ok {
		return false
	}
	accepted, _ := inputs[name].(bool)
	return accepted
}
