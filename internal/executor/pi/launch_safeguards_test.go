package pi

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

func TestLaunchSafeguardsNativeProcess(t *testing.T) {
	for _, worker := range []bool{false, true} {
		t.Run(map[bool]string{false: "inprocess", true: "worker"}[worker], func(t *testing.T) {
			f := enginelaunch.NewLaunchFixture(t)
			var resume *coreexecutor.AffinitySession
			for _, turn := range []string{"fresh", "resume"} {
				t.Run(turn, func(t *testing.T) {
					cfg := executor.ExecutorConfig{Name: "engine-p", Model: "model-a", Invocation: &executor.InvocationSettings{Session: retainedRequest(t, f.Root, resume)}}
					look := func(string) (string, error) { return f.Binary, nil }
					factory := NewAdapterFactory(look)
					if worker {
						factory = NewWorkerAdapterFactory(false, coreexecutor.VerbosityQuiet, look)
					}
					resume = f.RunConfig(t, factory, cfg)
					if resume == nil {
						t.Fatal("native session not captured")
					}
				})
			}
		})
	}
}
