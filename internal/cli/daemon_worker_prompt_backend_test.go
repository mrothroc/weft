package cli

import (
	"testing"

	coreworker "wefthq.dev/weft/core/worker"
)

// The protocol-vs-in-process parity tests for the prompt-context backend
// (host NewPluginPromptContextBackend × the plugin's real daemon.prompt_*
// handlers and in-process extractor oracle) live with the plugin in
// plugins/weft-local/pluginserver/host_backend_parity_test.go. This file
// keeps only the host-side behavior that needs no plugin import.

// TestPromptContextBackend_DegradesOnRouterError verifies fail-open behavior: a
// routing error yields zero-valued Extract and an unchanged Augment spec rather
// than corrupting the lease.
func TestPromptContextBackend_DegradesOnRouterError(t *testing.T) {
	backend := NewPluginPromptContextBackend(errorDaemonRouter{})

	if got := backend.Extract([]byte(`{"task":{"title":"x"}}`)); (got != coreworker.PromptFields{}) {
		t.Errorf("degraded Extract = %+v, want zero", got)
	}
	in := []byte(`{"task":{"title":"x"}}`)
	if got := backend.Augment(in, "T", "Ti", "D"); string(got) != string(in) {
		t.Errorf("degraded Augment = %s, want input unchanged", got)
	}
}

// TestPromptContextBackend_NoPluginWorkflowImport locks the domain-neutrality
// AC: prompt extraction routes over the daemon.prompt_* protocol, not via an
// in-process SDLC import.
func TestPromptContextBackend_NoPluginWorkflowImport(t *testing.T) {
	assertFileHasNoImportPrefix(t, "daemon_worker_prompt_backend.go", "wefthq.dev/weft/plugins/weft-local")
}
