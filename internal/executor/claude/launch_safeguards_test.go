package claude

import (
	"os"
	"path/filepath"
	"testing"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/testutil/enginelaunch"
)

func TestLaunchSafeguardsProcess(t *testing.T) {
	for _, worker := range []bool{false, true} {
		t.Run(map[bool]string{false: "inprocess", true: "worker"}[worker], func(t *testing.T) {
			f := enginelaunch.NewLaunchFixture(t)
			var factory executor.AdapterFactory
			bin := filepath.Join(f.Root, "bin")
			if err := os.Mkdir(bin, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(f.Binary, filepath.Join(bin, "claude")); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			factory = NewAdapterFactory(nil)
			if worker {
				factory = NewWorkerAdapterFactory(f.Source, coreexecutor.VerbosityQuiet)
			}
			f.Run(t, factory)
		})
	}
}
