//go:build engine_push_live && (darwin || linux)

package opencode

import (
	"testing"
	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/testutil/enginelaunch"
)

func TestLiveLaunchSafeguards(t *testing.T) {
	enginelaunch.RunLiveLaunchSafeguards(t, "opencode", func(binary string, worker bool, root string) executor.AdapterFactory {
		look := func(string) (string, error) { return binary, nil }
		if worker {
			return NewWorkerAdapterFactory(false, coreexecutor.VerbosityQuiet, look)
		}
		return NewAdapterFactory(look)
	})
}
