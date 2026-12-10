package cli

import (
	"testing"
	"wefthq.dev/weft/core/worker"
)

func TestPromptBackendWrapperRetainsObserver(t *testing.T) {
	extractor := NewPluginPromptContextBackend(errorDaemonRouter{})
	if _, ok := extractor.(worker.PromptCapabilityObserver); !ok {
		t.Fatal("pool CLI wrapper erased prompt capability observer")
	}
}
