// Package process provides workflow orchestration via YAML process definitions.
// Executes state machines and gates without domain knowledge.
// Status values and transition rules are provided as configuration.
//
// This package contains the portable kernel: ProcessDefinition, StateMachine,
// ParseProcessYAML, and embedded process YAML assets. Domain-specific
// orchestration (GateRegistry, PreconditionRegistry, Orchestrator) remains
// in internal/process.
package process
