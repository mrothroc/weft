package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/redaction"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
)

// rawRuntimeSpellingCase is one operator-typed runtime-dir spelling paired with
// the credential value that redaction must find inside it. The secret is
// arranged so that canonicalizing the spelling (filepath.Clean removes the
// uncleaned segment; EvalSymlinks removes the symlinked parent) would drop it
// out of the generated inventory.
type rawRuntimeSpellingCase struct {
	raw    string
	secret string
}

// newRawRuntimeSpellingCases builds the two spellings under one temp parent: a
// path under a symlinked parent whose own name is the secret, and an uncleaned
// "link/./pool-uncleaned-secret" path whose secret includes the "/./" that
// Clean would collapse away.
func newRawRuntimeSpellingCases(t *testing.T) []rawRuntimeSpellingCase {
	t.Helper()
	parent := t.TempDir()

	symlinkSecret := "symlinked-runtime-spelling"
	physicalA := filepath.Join(parent, "physical-a")
	if err := os.Mkdir(physicalA, 0o700); err != nil {
		t.Fatal(err)
	}
	linkA := filepath.Join(parent, symlinkSecret)
	if err := os.Symlink(physicalA, linkA); err != nil {
		t.Fatal(err)
	}
	rawA := filepath.Join(linkA, "pool-raw")
	if err := os.Mkdir(rawA, 0o700); err != nil {
		t.Fatal(err)
	}

	physicalB := filepath.Join(parent, "physical-b")
	if err := os.Mkdir(physicalB, 0o700); err != nil {
		t.Fatal(err)
	}
	linkB := filepath.Join(parent, "link")
	if err := os.Symlink(physicalB, linkB); err != nil {
		t.Fatal(err)
	}
	rawB := linkB + string(filepath.Separator) + "." + string(filepath.Separator) + "pool-uncleaned-secret"
	if err := os.Mkdir(rawB, 0o700); err != nil {
		t.Fatal(err)
	}

	return []rawRuntimeSpellingCase{
		{raw: rawA, secret: symlinkSecret},
		{raw: rawB, secret: "." + string(filepath.Separator) + "pool-uncleaned-secret"},
	}
}

// privateRuntimeRoot returns an explicit runtime root that meets the 0700
// contract regardless of the host umask; a bare t.TempDir() can be 0755.
func privateRuntimeRoot(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "runtime")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	return root
}

func captureRuntimeRegistry(t *testing.T, constructor *func(runtimepath.Inputs) (*runtimeregistry.Registry, error)) **runtimeregistry.Registry {
	t.Helper()
	previous := *constructor
	var captured *runtimeregistry.Registry
	*constructor = func(inputs runtimepath.Inputs) (*runtimeregistry.Registry, error) {
		reg, err := runtimeregistry.NewWithInputs(inputs)
		captured = reg
		return reg, err
	}
	t.Cleanup(func() { *constructor = previous })
	return &captured
}

// TestWorkerLossEntryPointCarriesRawRuntimeSpelling proves the lease-loss
// observer builds its registry from the raw invocation spelling and that a
// secret inside that spelling makes the publication write fail closed with the
// generated-output collision before any effect.
func TestWorkerLossEntryPointCarriesRawRuntimeSpelling(t *testing.T) {
	for i, c := range newRawRuntimeSpellingCases(t) {
		t.Run(fmt.Sprintf("case-%d", i), func(t *testing.T) {
			t.Setenv("WEFT_API_TOKEN", c.secret)
			inputs := runtimepath.Inputs{Home: t.TempDir(), RuntimeDir: c.raw}
			captured := captureRuntimeRegistry(t, &newRuntimeRegistryForLoss)
			closeObserver := installWorkerLossObserver(&worker.WorkerLoop{}, "raw-spelling-worker", t.TempDir(), inputs)
			t.Cleanup(closeObserver)
			if *captured == nil {
				t.Fatal("loss observer did not build a registry")
			}
			if !slices.Contains((*captured).GeneratedPaths("raw-spelling-worker"), c.raw) {
				t.Fatalf("raw runtime spelling %q absent from %q", c.raw, (*captured).GeneratedPaths("raw-spelling-worker"))
			}
			identity := runtimeregistry.Entry{WorkerID: "raw-spelling-worker", PID: os.Getpid(), Mode: runtimeregistry.ModeForeground}
			loss := executor.LeaseLoss{ExecutionID: "execution", TaskID: "task", Lease: executor.LeaseRef{Token: "token", Generation: "1"}, ObservedAt: time.Now().UTC()}
			err := (*captured).RecordLeaseLoss(identity, loss, "confirmed")
			var unsafe *redaction.UnsafeGeneratedOutputError
			if !errors.As(err, &unsafe) || unsafe.Reason != "literal_collision" {
				t.Fatalf("raw-spelling lease-loss write not refused with literal_collision: %v", err)
			}
		})
	}

	t.Run("control", func(t *testing.T) {
		inputs := runtimepath.Inputs{Home: t.TempDir(), RuntimeDir: privateRuntimeRoot(t)}
		captured := captureRuntimeRegistry(t, &newRuntimeRegistryForLoss)
		closeObserver := installWorkerLossObserver(&worker.WorkerLoop{}, "control-worker", t.TempDir(), inputs)
		t.Cleanup(closeObserver)
		if *captured == nil {
			t.Fatal("loss observer did not build a registry")
		}
		identity := runtimeregistry.Entry{WorkerID: "control-worker", PID: os.Getpid(), StartedAt: time.Now().UTC(), Mode: runtimeregistry.ModeForeground}
		if err := (*captured).Write(identity); err != nil {
			t.Fatalf("control seed write: %v", err)
		}
		loss := executor.LeaseLoss{ExecutionID: "execution", TaskID: "task", Lease: executor.LeaseRef{Token: "token", Generation: "1"}, ObservedAt: time.Now().UTC()}
		if err := (*captured).RecordLeaseLoss(identity, loss, "confirmed"); err != nil {
			t.Fatalf("control lease-loss write refused: %v", err)
		}
	})
}

// TestWorkerProcessDrainEntryPointCarriesRawRuntimeSpelling proves the
// process-drain observer builds its registry from the raw invocation spelling
// and that a secret inside that spelling makes the marker write fail closed with
// the generated-output collision before any effect.
func TestWorkerProcessDrainEntryPointCarriesRawRuntimeSpelling(t *testing.T) {
	status := func() public.WorkerProcessDrainStatus {
		return public.WorkerProcessDrainStatus{Provider: "provider", TaskID: "task", ExecutionID: "execution", LeaseID: "fingerprint", State: "legacy_unproven_settle", ObservedAt: time.Now().UTC(), Drain: &public.ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{}}}
	}
	for i, c := range newRawRuntimeSpellingCases(t) {
		t.Run(fmt.Sprintf("case-%d", i), func(t *testing.T) {
			t.Setenv("WEFT_API_TOKEN", c.secret)
			inputs := runtimepath.Inputs{Home: t.TempDir(), RuntimeDir: c.raw}
			captured := captureRuntimeRegistry(t, &newRuntimeRegistryForProcessDrain)
			backend := &pluginWorkerBackend{}
			closeObserver := installWorkerProcessDrainObserver(backend, "raw-spelling-worker", t.TempDir(), inputs)
			t.Cleanup(closeObserver)
			if *captured == nil {
				t.Fatal("process-drain observer did not build a registry")
			}
			if !slices.Contains((*captured).GeneratedPaths("raw-spelling-worker"), c.raw) {
				t.Fatalf("raw runtime spelling %q absent from %q", c.raw, (*captured).GeneratedPaths("raw-spelling-worker"))
			}
			identity := runtimeregistry.Entry{WorkerID: "raw-spelling-worker", PID: os.Getpid(), Mode: runtimeregistry.ModeForeground}
			err := (*captured).RecordProcessDrain(identity, status())
			var unsafe *redaction.UnsafeGeneratedOutputError
			if !errors.As(err, &unsafe) || unsafe.Reason != "literal_collision" {
				t.Fatalf("raw-spelling process-drain write not refused with literal_collision: %v", err)
			}
		})
	}

	t.Run("control", func(t *testing.T) {
		inputs := runtimepath.Inputs{Home: t.TempDir(), RuntimeDir: privateRuntimeRoot(t)}
		captured := captureRuntimeRegistry(t, &newRuntimeRegistryForProcessDrain)
		backend := &pluginWorkerBackend{}
		closeObserver := installWorkerProcessDrainObserver(backend, "control-worker", t.TempDir(), inputs)
		t.Cleanup(closeObserver)
		if *captured == nil {
			t.Fatal("process-drain observer did not build a registry")
		}
		identity := runtimeregistry.Entry{WorkerID: "control-worker", PID: os.Getpid(), StartedAt: time.Now().UTC(), Mode: runtimeregistry.ModeForeground}
		if err := (*captured).Write(identity); err != nil {
			t.Fatalf("control seed write: %v", err)
		}
		if err := (*captured).RecordProcessDrain(identity, status()); err != nil {
			t.Fatalf("control process-drain write refused: %v", err)
		}
	})
}

// TestWorkerRosterEntryPointCarriesRawRuntimeSpelling proves `worker list`
// builds its registry from the raw invocation spelling and carries that spelling
// into the generated inventory.
func TestWorkerRosterEntryPointCarriesRawRuntimeSpelling(t *testing.T) {
	previousProject := activeProjectLocation
	activeProjectLocation = &projectLocation{}
	t.Cleanup(func() { activeProjectLocation = previousProject })
	oldFleet, oldDrain := workerFleetAdvertised, processDrainListingAdvertised
	workerFleetAdvertised = func() bool { return false }
	processDrainListingAdvertised = func() bool { return false }
	t.Cleanup(func() {
		workerFleetAdvertised, processDrainListingAdvertised = oldFleet, oldDrain
	})

	for i, c := range newRawRuntimeSpellingCases(t) {
		t.Run(fmt.Sprintf("case-%d", i), func(t *testing.T) {
			inputs := runtimepath.Inputs{Home: t.TempDir(), RuntimeDir: c.raw}
			captured := captureRuntimeRegistry(t, &newRuntimeRegistryForRoster)
			cmd := &cobra.Command{}
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			if err := runWorkerListRoster(cmd, false, inputs); err != nil {
				t.Fatalf("runWorkerListRoster: %v", err)
			}
			if *captured == nil {
				t.Fatal("roster did not build a registry")
			}
			if !slices.Contains((*captured).GeneratedPaths("worker-id"), c.raw) {
				t.Fatalf("raw runtime spelling %q absent from %q", c.raw, (*captured).GeneratedPaths("worker-id"))
			}
		})
	}
}
