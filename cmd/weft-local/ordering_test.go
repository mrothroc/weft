package main

import (
	"strings"
	"testing"

	local "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

func TestServerOrderingClassificationComplete(t *testing.T) {
	p, err := local.New("", local.WithProjectRoot(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	registry := pluginserver.NewRegistry()
	if _, err := pluginserver.RegisterStdioHandlers(registry, p, nil); err != nil {
		t.Fatal(err)
	}
	if err := pluginserver.ValidateOrdering(registry); err != nil {
		t.Fatal(err)
	}
	registry.Register("daemon", "unclassified_test_method", nil)
	if err := pluginserver.ValidateOrdering(registry); err == nil || !strings.Contains(err.Error(), "daemon.unclassified_test_method") {
		t.Fatalf("missing method was not reported: %v", err)
	}
}
