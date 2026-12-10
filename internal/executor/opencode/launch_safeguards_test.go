package opencode

import (
	"testing"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/testutil/enginelaunch"
)

func TestLaunchSafeguardsProcess(t *testing.T) {
	for _, worker := range []bool{false, true} {
		t.Run(map[bool]string{false: "inprocess", true: "worker"}[worker], func(t *testing.T) {
			f := enginelaunch.NewLaunchFixture(t)
			look := func(string) (string, error) { return f.Binary, nil }
			var factory executor.AdapterFactory
			factory = NewAdapterFactory(look)
			if worker {
				factory = NewWorkerAdapterFactory(false, coreexecutor.VerbosityQuiet, look)
			}
			f.Run(t, factory)
		})
	}
}
