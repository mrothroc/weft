//go:build unix

package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/worker/runtimepath"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

func TestAdhocCrashReceiverHelper(t *testing.T) {
	root := os.Getenv("WEFT_CRASH_COORD_ROOT")
	if root == "" {
		t.Skip("subprocess entry only")
	}
	inputs := copyCoordInputs(t, runtimepath.Capture())
	// These files and environment belong exclusively to the parent fixture.
	dir, err := os.OpenRoot(os.Getenv("WEFT_CRASH_COORD_DIR"))
	if err != nil {
		t.Fatal(err)
	}
	file, err := dir.Open("request.json")
	if err != nil {
		_ = dir.Close()
		t.Fatal(err)
	}
	request, err := io.ReadAll(file)
	err = errors.Join(err, file.Close(), dir.Close())
	if err != nil {
		t.Fatal(err)
	}
	store, err := storeinit.OpenSQLite(filepath.Join(root, ".weft", "sdlc.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	plugin, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root), weftlocal.WithRuntimeInputs(inputs))
	if err != nil {
		t.Fatal(err)
	}
	registry := NewRegistry()
	issuer, err := coreproto.DecodeAdhocIssuerBootstrap(json.RawMessage(os.Getenv(coreproto.AdhocReferenceBootstrapEnv)))
	if err != nil {
		t.Fatal(err)
	}
	registerTaskAdhocHandlers(t, registry, plugin, issuer, nil)
	if _, err := registry.HandleRequest(t.Context(), "crash-receiver", daemonproto.ComponentDaemon, os.Getenv("WEFT_CRASH_COORD_METHOD"), request); err != nil {
		t.Fatal(err)
	}
	// Abrupt process death after SQLite COMMIT: no response, defers or normal
	// store/plugin Close. The parent's exact receipt inspection is the recovery.
	os.Exit(17)
}
func crashCoordinationReceiver(t *testing.T, f *coordFixture, method string, raw []byte, bootstrap coreproto.AdhocIssuerBootstrap) {
	t.Helper()
	dir := t.TempDir()
	request := filepath.Join(dir, "request.json")
	if err := os.WriteFile(request, raw, 0600); err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// #nosec G702 -- re-exec this go-test-built binary with fixed argv; no shell or caller-selected executable.
	cmd := exec.Command(binary, "-test.run=^TestAdhocCrashReceiverHelper$", "-test.v")
	publicKeys, err := json.Marshal(bootstrap)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Env = append(f.environ(t), coreproto.AdhocReferenceBootstrapEnv+"="+string(publicKeys), "WEFT_CRASH_COORD_ROOT="+f.root, "WEFT_CRASH_COORD_DIR="+dir, "WEFT_CRASH_COORD_METHOD="+method)
	output, err := os.Create(filepath.Join(dir, "receiver.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = output.Close() }()
	cmd.Stdout = output
	cmd.Stderr = output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// Capture may see the intentional exit before args become readable. Wait and
	// exit 17 remain definitive death; no unverified PID is ever signalled.
	identity, probeErr := procidentity.Capture(context.Background(), cmd.Process.Pid)
	err = cmd.Wait()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 17 {
		data, _ := os.ReadFile(filepath.Join(dir, "receiver.log"))
		t.Fatalf("receiver did not crash at commit: %v\n%s", err, data)
	}
	live, err := procidentity.Probe(cmd.Process.Pid)
	if err == nil && (probeErr != nil || identity.Matches(live)) {
		t.Fatalf("receiver PID %d survives crash", cmd.Process.Pid)
	}
	t.Logf("coordination receiver PID %d committed, exited 17, and was reaped", cmd.Process.Pid)
}

func TestAdhocReferenceLostCommitReply(t *testing.T) {
	t.Parallel()
	referenceReceiverLostReply(t, false)
}
func TestAdhocReferenceLostCancelReply(t *testing.T) {
	t.Parallel()
	referenceReceiverLostReply(t, true)
}

func referenceReceiverLostReply(t *testing.T, cancellation bool) {
	t.Helper()
	f := newCoordFixture(t)
	p := f.issue(t, f.request(t, "reserve"))
	method := coreproto.MethodTaskAdhocReserve
	var value any = p
	if cancellation {
		control, err := f.host.CancelTaskEffect(t.Context(), f.adapter.Grant, p)
		if err != nil {
			t.Fatal(err)
		}
		value = control
		method = coreproto.MethodTaskAdhocCancel
	}
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.host.Close(); err != nil {
		t.Fatal(err)
	}
	crashCoordinationReceiver(t, f, method, raw, f.adapter.Bootstrap)
	host, err := reopenReferenceHost(t, f)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := host.Close(); err != nil {
			t.Error(err)
		}
	}()
	f.host = host
	f.adapter.Authority = host
	if err = host.Fence(t.Context(), f.adapter.Grant); err == nil {
		t.Fatal("lost reply permitted retirement without an outcome")
	}
	for range 2 {
		if cancellation {
			err = f.adapter.Cancel(t.Context(), p)
		} else {
			_, err = f.adapter.Inspect(t.Context(), p)
		}
		if err != nil {
			t.Fatal("exact historical outcome recovery failed", err)
		}
	}
	if f.count(t, "adhoc_effect_consumptions") != 1 {
		t.Fatal("recovery repeated the native transaction")
	}
	if err = host.Fence(t.Context(), f.adapter.Grant); err != nil {
		t.Fatal(err)
	}
	if cancellation {
		delayed, _ := json.Marshal(p)
		if _, err = f.adapter.Call(t.Context(), coreproto.MethodTaskAdhocReserve, delayed); err == nil {
			t.Fatal("delayed effect crossed the cancellation tombstone")
		}
		if f.count(t, "adhoc_task_guards") != 0 {
			t.Fatal("cancelled reference created a guard")
		}
	} else {
		if err = f.adapter.UnlockTask(t.Context(), f.task, f.adapter.Binding.ActorID); err != nil {
			t.Fatal(err)
		}
		if _, err = f.adapter.Execute(t.Context(), f.request(t, "release")); err != nil {
			t.Fatal(err)
		}
		if f.count(t, "adhoc_task_guards") != 0 {
			t.Fatal("historical receipt recovery stranded the reservation")
		}
	}
}
