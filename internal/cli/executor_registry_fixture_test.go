package cli

import (
	"testing"
	coreexec "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/executor"
)

func mustWorkerRegistry(t *testing.T, cfg *daemon.Config, root string, verbosity coreexec.Verbosity) *executor.ExecutorRegistry {
	t.Helper()
	r, err := buildWorkerRegistry(cfg, root, verbosity)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
