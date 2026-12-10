package cli

import (
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/runcomposition"
)

// NewPluginPromptContextBackend uses the shared pool/ad hoc provider factory.
func NewPluginPromptContextBackend(router DaemonRouter) worker.PromptContextExtractor {
	return runcomposition.NewPluginPromptContextBackend(router)
}
