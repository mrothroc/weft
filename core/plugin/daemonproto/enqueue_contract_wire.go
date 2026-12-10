package daemonproto

import "wefthq.dev/weft/core/executor"

// EnqueueContract defines execution constraints for an enqueued task.
type EnqueueContract struct {
	ExecutionSettingsVersion int                                `json:"execution_settings_version,omitempty"`
	ExecutorOptions          map[string]string                  `json:"executor_options,omitempty"`
	ExecutorDefaults         executor.ExecutionSettingsSnapshot `json:"executor_defaults,omitempty"`
	ExecutionTimeout         string                             `json:"execution_timeout"`
	RevisionBudget           int                                `json:"revision_budget"`
	GateNames                []string                           `json:"gate_names,omitempty"`
	WorkspaceMode            string                             `json:"workspace_mode,omitempty"`
	WorkspaceURI             string                             `json:"workspace_uri,omitempty"`
	WorkspaceSHA256          string                             `json:"workspace_sha256,omitempty"`
	Model                    string                             `json:"model,omitempty"`

	// ProviderOptions carries opaque, per-dispatch options forwarded
	// verbatim to the selected dispatch provider. The host neither names
	// nor interprets specific keys — the provider owns their meaning,
	// validation, and translation onto its own wire contract. This keeps
	// generic host code free of provider-shaped execution vocabulary.
	ProviderOptions map[string]string `json:"provider_options,omitempty"`
}
