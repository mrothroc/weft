package process

// This file re-exports core/process types for internal use.
// The canonical implementations live in core/process; this package
// adds internal-only extensions (Orchestrator, GateRegistry, etc.)
// that depend on internal/ packages.

import coreprocess "wefthq.dev/weft/core/process"

// Type aliases — all consumers in internal/ can continue importing
// "wefthq.dev/weft/internal/process" and get the core types.
type (
	ProcessDefinition   = coreprocess.ProcessDefinition
	State               = coreprocess.State
	GateBinding         = coreprocess.GateBinding
	PreconditionBinding = coreprocess.PreconditionBinding
	GateConfig          = coreprocess.GateConfig
	StochasticProvider  = coreprocess.StochasticProvider
	ProcessParams       = coreprocess.ProcessParams
	EscalationPolicy    = coreprocess.EscalationPolicy
)

// ParseProcessYAML delegates to the core implementation.
var ParseProcessYAML = coreprocess.ParseProcessYAML

// Terminal-kind metadata values, re-exported from core/process so internal
// consumers classify terminal states by declared metadata without importing
// core/process directly.
const (
	TerminalKindSuccess = coreprocess.TerminalKindSuccess
	TerminalKindFailure = coreprocess.TerminalKindFailure
)
