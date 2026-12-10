//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/spf13/cobra"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/redaction"
	"wefthq.dev/weft/internal/worker/logsink"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
	"wefthq.dev/weft/internal/worker/workerscope"
)

func TestIdentityCaptureCollectorChild(t *testing.T) {
	args := os.Args
	if len(args) < 3 || args[len(args)-2] != "identity-collector" {
		return
	}
	observer := os.NewFile(12, "identity-observer")
	syscall.CloseOnExec(12)
	if err := runWorkerLogCollector(args[len(args)-1], logsink.Options{ObserveOpen: func(path string) {
		_ = json.NewEncoder(observer).Encode(identityObservation{Kind: "CREATE", Path: path})
	}}); err != nil {
		os.Exit(2)
	}
	os.Exit(0)
}
func TestIdentityCaptureWorkerChild(t *testing.T) {
	args := os.Args
	if len(args) < 4 || args[len(args)-3] != "identity-worker" {
		return
	}
	id, path := args[len(args)-2], args[len(args)-1]
	observer := os.NewFile(5, "identity-observer")
	syscall.CloseOnExec(5)
	defer func() { _ = observer.Close() }()
	boot, err := consumeHeadlessStartup()
	if err != nil {
		t.Fatal(err)
	}
	exe, _ := os.Executable()
	captureCollectorCommand = func(_, p string) *exec.Cmd {
		cmd := exec.Command(exe, "-test.run=^TestIdentityCaptureCollectorChild$", "--", "identity-collector", p) // #nosec G702 -- exe is this test executable; arguments are separate and parent-owned.
		cmd.ExtraFiles = []*os.File{observer}
		return cmd
	}
	startupReg, e := runtimeregistry.NewAt(filepath.Dir(path))
	if e != nil {
		t.Fatal(e)
	}
	if e = admitWorkerGenerated(startupReg, id, runtimeregistry.ModeHeadless, path); e != nil {
		t.Fatal(e)
	}
	c, err := startCaptureContext(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	birth, err := procidentity.Probe(c.cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if err = boot.writeCollectorIdentity(c.cmd.Process.Pid, birth.StartedAt); err != nil {
		t.Fatal(err)
	}
	reg, err := runtimeregistry.NewAt(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	reg.ObserveWrite = func(path string, data []byte) {
		_ = json.NewEncoder(observer).Encode(identityObservation{Kind: "REGISTRY_TEMP_WRITE", Path: path, Data: data})
	}
	if err = writeSelfEntry(reg, id, runtimeregistry.ModeHeadless, path); err != nil {
		t.Fatal(err)
	}
	if err = boot.ready(); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("WEFT_TEST_PEM_STREAM") == "1" {
		m, e := redaction.Environment(os.Environ())
		if e != nil {
			t.Fatal(e)
		}
		stream := redaction.NewStreamWithOptions(m, redaction.StreamOptions{Mode: redaction.SharedFragments, Patterns: true})
		text := "before\n-----BEGIN PRIVATE KEY-----\nsecretkeymaterial\n-----END PRIVATE KEY-----\nafter\n"
		for n := 0; n < len(text); n++ {
			for _, safe := range stream.Push(text[n : n+1]) {
				if _, e = os.Stdout.WriteString(safe); e != nil {
					t.Fatal(e)
				}
			}
		}
		for _, safe := range stream.Finish() {
			if _, e = os.Stdout.WriteString(safe); e != nil {
				t.Fatal(e)
			}
		}
	}
	if _, err = os.Stdout.WriteString("safe identity control\n"); err != nil {
		t.Fatal(err)
	}
	if err = c.Close(); err != nil {
		t.Fatal(err)
	}
	boot.finish()
	os.Exit(0)
}

func TestWorkerLogCaptureDynamicIdentityCollision(t *testing.T) {
	if os.Getenv("WEFT_TEST_IDENTITY_DRIVER") != "1" {
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(self, "-test.run=^TestWorkerLogCaptureDynamicIdentityCollision$")
		cmd.Env = append(os.Environ(), "WEFT_TEST_IDENTITY_DRIVER=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("isolated identity driver failed: %v\n%s", err, out)
		}
		return
	}

	admissionProject(t, "claude", true)
	reg := withTempRuntimeRegistry(t)
	secret, err := workerscope.LocalWorkerPrefix()
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("WEFT_TEST_PEM_STREAM") == "1" {
		secret = "ABCDEFGH"
	}
	t.Setenv("WEFT_API_TOKEN", secret)
	old := spawnHeadlessWorker
	defer func() { spawnHeadlessWorker = old }()
	observerR, observerW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = observerR.Close() }()
	defer func() { _ = observerW.Close() }()
	var observations []identityObservation
	observed := make(chan error, 1)
	go func() {
		d := json.NewDecoder(observerR)
		for {
			var o identityObservation
			err := d.Decode(&o)
			if err != nil {
				observed <- err
				return
			}
			observations = append(observations, o)
		}
	}()
	var child *headlessWorkerLaunch
	spawnHeadlessWorker = func(exe string, args []string, dir string, deadline time.Time, inputs runtimepath.ProcessInputs) (*headlessWorkerLaunch, error) {
		id := flagArgValue(args, "--"+flagHeadlessWorkerID)
		path := flagArgValue(args, "--"+flagHeadlessLogPath)
		originalCommand := headlessWorkerCommand
		headlessWorkerCommand = func(exe string, args ...string) *exec.Cmd {
			c := exec.Command(exe, args...)
			c.ExtraFiles = []*os.File{observerW}
			return c
		}
		defer func() { headlessWorkerCommand = originalCommand }()
		child, err = spawnOwnedHeadlessWorker(exe, []string{"-test.run=^TestIdentityCaptureWorkerChild$", "--", "identity-worker", id, path}, dir, deadline, inputs)
		if child != nil {
			child.releaseFn = func() error { return nil }
			_ = observerW.Close()
		}
		return child, err
	}
	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	err = runWorkerStartDetached(cmd, runtimepath.CaptureProcess())
	if os.Getenv("WEFT_TEST_PEM_STREAM") != "1" {
		// Inspect effects before the error: a mutation must fail on disclosure,
		// rather than an unrelated startup or cleanup error.
		files, scanErr := os.ReadDir(reg.BaseDir())
		if scanErr != nil {
			t.Fatal(scanErr)
		}
		for _, f := range files {
			data, readErr := os.ReadFile(filepath.Join(reg.BaseDir(), f.Name()))
			if readErr != nil {
				t.Fatal(readErr)
			}
			if strings.Contains(f.Name(), secret) || bytes.Contains(data, []byte(secret)) {
				t.Fatal("configured value exposed at actual create/temp-write boundary")
			}
		}
		if child != nil {
			_ = child.cmd.Process.Kill()
			_ = child.cmd.Wait()
		}
		var unsafe *redaction.UnsafeSecretError
		if len(files) != 0 || child != nil || !errors.As(err, &unsafe) {
			t.Fatalf("want typed admission refusal before any filesystem effect; err=%v files=%d spawned=%t", err, len(files), child != nil)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if child == nil {
		t.Fatal("no actual detached process")
	}
	if err = child.cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if err := <-observed; err != io.EOF {
		t.Fatal(err)
	}
	creates, writes := 0, 0
	for _, o := range observations {
		if o.Kind == "CREATE" {
			creates++
		}
		if o.Kind == "REGISTRY_TEMP_WRITE" {
			writes++
		}
		if strings.Contains(o.Path, secret) || bytes.Contains(o.Data, []byte(secret)) {
			t.Fatal("configured value exposed at actual create/temp-write boundary")
		}
	}
	if creates == 0 || writes == 0 {
		t.Fatal("missing actual create/temp-write receipts")
	}
	id := strings.TrimSpace(out.String())
	if strings.Contains(id, secret) {
		t.Fatal("configured value exposed in generated ID")
	}
	entry, err := reg.Read(id)
	if err != nil {
		t.Fatal(err)
	}
	if entry.WorkerID != id || entry.LogPath == "" {
		t.Fatal("actual registry missing")
	}
	files, err := os.ReadDir(reg.BaseDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.Contains(f.Name(), secret) {
			t.Fatal("configured value exposed at create path")
		}
		data, err := os.ReadFile(filepath.Join(reg.BaseDir(), f.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if os.Getenv("WEFT_TEST_PEM_STREAM") == "1" && strings.HasSuffix(f.Name(), ".log") {
			if bytes.Contains(data, []byte("secretkeymaterial")) || !bytes.Contains(data, []byte("before")) || !bytes.Contains(data, []byte("after")) {
				t.Fatal("original-byte PEM protection failed at persisted boundary")
			}
		}
		if bytes.Contains(data, []byte(secret)) {
			t.Fatal("configured value persisted in metadata")
		}
	}
}

type identityObservation struct {
	Kind string
	Path string
	Data []byte
}

func TestWorkerLogCollectorOriginalPEMMixedInventory(t *testing.T) {
	inputs := b1ProcessInputs(t)
	inputs.Paths = fixtureEnvironment(fixtureInputs{inputs.Paths}, "WEFT_TEST_PEM_STREAM", "1").Inputs
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := b1WorkerCommand(t.Context(), self, inputs, b1PEMDriver, "-test.run=^TestWorkerLogCaptureDynamicIdentityCollision$")
	cmd.Env = append(cmd.Env, "WEFT_TEST_IDENTITY_DRIVER=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("isolated identity driver failed: %v\n%s", err, out)
	}
}
