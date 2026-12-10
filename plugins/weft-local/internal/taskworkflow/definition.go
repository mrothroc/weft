// Package taskworkflow resolves workflow definitions and their local storage roles.
package taskworkflow

import (
	"context"

	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/workflows"
)

func BundledProvider() (process.ProcessProvider, error) {
	bundled, err := workflows.Bundled()
	if err != nil {
		return nil, err
	}
	return process.NewProcessProviderFromMap(bundled), nil
}

func Load(ctx context.Context, root, name string, provider process.ProcessProvider) (*process.ProcessDefinition, error) {
	return process.LoadWithProvider(ctx, root, name, provider)
}

func IsSuccess(def *process.ProcessDefinition, state string) bool {
	spec := def.States[state]
	return spec.Terminal && spec.TerminalKind == process.TerminalKindSuccess
}
