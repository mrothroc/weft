//go:build engine_push_live && (darwin || linux)

package pi

import (
	"testing"
	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/testutil/enginelaunch"
)

func TestLiveLaunchSafeguards(t *testing.T) {
	enginelaunch.RunLiveLaunchSafeguards(t, "pi", liveLaunchFactory)
}

func TestLiveLaunchAuthentication(t *testing.T) {
	enginelaunch.RunLiveLaunchAuthentication(t, "pi", liveLaunchFactory)
}

func liveLaunchFactory(binary string, worker bool, root string) executor.AdapterFactory {
	look := func(string) (string, error) { return binary, nil }
	if worker {
		return NewWorkerAdapterFactory(false, coreexecutor.VerbosityQuiet, look)
	}
	return NewAdapterFactory(look)
}
