package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
)

func TestM0WorkerRelativeHomeRefusesBeforeEffects(t *testing.T) {
	for _, mode := range []string{"foreground", "headless", "detached"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			t.Chdir(root)
			t.Setenv("HOME", "relative-runtime")
			t.Setenv(runtimepath.Env, "")
			previousProject := activeProjectLocation
			activeProjectLocation = &projectLocation{}
			t.Cleanup(func() { activeProjectLocation = previousProject })
			accessedRegistry := false
			previousRegistry := newRuntimeRegistry
			newRuntimeRegistry = func(runtimepath.Inputs) (*runtimeregistry.Registry, error) {
				accessedRegistry = true
				return nil, errors.New("unexpected registry access")
			}
			t.Cleanup(func() { newRuntimeRegistry = previousRegistry })
			command := &cobra.Command{}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			command.SetContext(ctx)
			registered := false
			stubWorkerOperators(t, workerOperatorStubs{register: func(context.Context, coreworker.WorkerIdentity, string) (string, error) {
				registered = true
				return "", errors.New("unexpected registration")
			}})
			var err error
			switch mode {
			case "foreground":
				err = runWorkerStartForeground(command, captureFixtureInputs().Inputs)
			case "headless":
				err = runHeadlessWorkerChild(command, "child", filepath.Join(root, "capture.log"), captureFixtureInputs().Inputs)
			case "detached":
				err = runWorkerStartDetached(command, runtimepath.CaptureProcess())
			}
			startupErr := err
			entries, err := os.ReadDir(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("refused startup changed the source: %v", entries)
			}
			if registered {
				t.Fatal("refused startup reached worker registration")
			}
			if accessedRegistry {
				t.Fatal("refused startup reached the creating registry boundary")
			}
			if startupErr == nil || !strings.Contains(startupErr.Error(), "worker runtime HOME must be absolute") {
				t.Fatalf("relative HOME not refused first: %v", startupErr)
			}
		})
	}
}

func TestM0StartupEnrollmentCost(t *testing.T) {
	runtimeenv.SetRuntimeRoot(t)
	root := t.TempDir()
	const samples = 20
	started := time.Now()
	for range samples {
		_, finish, err := maintenance.StartHost(t.Context(), root, "measurement")
		if err != nil {
			t.Fatal(err)
		}
		if err = finish(); err != nil {
			t.Fatal(err)
		}
	}
	elapsed := time.Since(started)
	t.Logf("durable start/close/retire: samples=%d total=%s mean=%s", samples, elapsed, elapsed/samples)
}
