//go:build engine_push_live && (darwin || linux)

package claude

import (
	"testing"
	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/testutil/enginelaunch"
)

func TestLiveLaunchSafeguards(t *testing.T) {
	enginelaunch.RunLiveLaunchSafeguards(t, "claude", func(binary string, worker bool, root string) executor.AdapterFactory {
		if worker {
			return NewWorkerAdapterFactory(root, coreexecutor.VerbosityQuiet)
		}
		return NewAdapterFactory(nil)
	})
}
