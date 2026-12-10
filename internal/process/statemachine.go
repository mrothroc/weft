package process

// This file re-exports core/process state machine types for internal use.

import coreprocess "wefthq.dev/weft/core/process"

// Type aliases for the state machine.
type (
	StatusConfig = coreprocess.StatusConfig
	StateMachine = coreprocess.StateMachine
)

// Function re-exports.
var (
	NewStateMachineFromConfig = coreprocess.NewStateMachineFromConfig
	NewStateMachine           = coreprocess.NewStateMachine
)
