//go:build engine_push_live && (darwin || linux)

package codex

import (
	"testing"
	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/testutil/enginelaunch"
)

func TestLiveLaunchSafeguards(t *testing.T) {
	enginelaunch.RunLiveLaunchSafeguards(t, "codex", liveLaunchFactory)
}

func TestLiveLaunchAuthentication(t *testing.T) {
	enginelaunch.RunLiveLaunchAuthentication(t, "codex", liveLaunchFactory)
}

func liveLaunchFactory(binary string, worker bool, root string) executor.AdapterFactory {
	look := func(string) (string, error) { return binary, nil }
	if worker {
		return NewWorkerAdapterFactory(coreexecutor.VerbosityQuiet, look)
	}
	return NewAdapterFactory(look)
}
