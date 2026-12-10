package weftlocal

import "wefthq.dev/weft/internal/worker/runtimepath"

// WithRuntimeInputs supplies the child composition root's captured path inputs.
func WithRuntimeInputs(inputs runtimepath.Inputs) Option {
	inputs.Environment = append([]string(nil), inputs.Environment...)
	return func(p *Plugin) { p.runtimeInputs = inputs }
}

func (p *Plugin) RuntimeInputs() runtimepath.Inputs {
	inputs := p.runtimeInputs
	inputs.Environment = append([]string(nil), inputs.Environment...)
	return inputs
}
