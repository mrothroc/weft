package cli

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestWorkerSelectedRuntimeDiagnostics(t *testing.T) {
	oldFleet, oldDrain := workerFleetAdvertised, processDrainListingAdvertised
	t.Cleanup(func() { workerFleetAdvertised, processDrainListingAdvertised = oldFleet, oldDrain })
	// Exercise local runtime diagnostics without selecting a daemon provider.
	workerFleetAdvertised = func() bool { return false }
	processDrainListingAdvertised = func() bool { return false }
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, override := range []string{"", filepath.Join(t.TempDir(), "pool")} {
		t.Setenv(runtimepath.Env, override)
		layout, err := runtimepath.Current()
		if err != nil {
			t.Fatal(err)
		}
		for _, action := range []string{"list", "logs", "stop", "stop-all"} {
			t.Run(action, func(t *testing.T) {
				var out bytes.Buffer
				cmd := &cobra.Command{}
				cmd.SetOut(&out)
				var err error
				bindProcessProject(t)
				switch action {
				case "list":
					err = runWorkerListRoster(cmd, false, testRuntimeInputs())
				case "logs":
					err = runWorkerLogs(cmd, "absent", 10, testRuntimeInputs())
				case "stop":
					err = runWorkerStop(cmd, []string{"absent"}, false, testRuntimeInputs())
				case "stop-all":
					err = runWorkerStop(cmd, nil, true, testRuntimeInputs())
				}
				text := out.String()
				if err != nil {
					text += err.Error()
				}
				if !strings.Contains(text, layout.Root) {
					t.Fatalf("%s did not name selected root %q: %s", action, layout.Root, text)
				}
			})
		}
	}
}
