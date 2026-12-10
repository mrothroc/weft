//go:build darwin || linux

package cli

// The fd-redirect capture (worker_start_dup_*.go) and the SIGQUIT this test
// sends are darwin/linux only, so the crash-capture test lives in this
// constrained file.

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/internal/worker/logsink"
)

// --- crash capture: the runtime's fatal output must survive the process. ---

// crashChildSecret is the fake credential the child leaks into its ordinary
// log line. It is exported to the child via WEFT_API_TOKEN (a key
// logsink.DefaultRedactor knows), so write-time redaction masks it.
const crashChildSecret = "crashchildapitoken0123456789abcdef"

// TestWorkerCrashCaptureChild is the child half of the crash-capture test. It
// runs ONLY when re-exec'd with the sentinel env; a normal `go test` run skips
// it. It captures output, emits an ordinary line carrying a secret, then dies
// by the runtime fatal path named in WEFT_TEST_CRASH_MODE: a SIGQUIT dump or an
// unhandled panic. It deliberately never calls capture.Close() — the process is
// supposed to die mid-capture, which is the whole point.
func TestWorkerCrashCaptureChild(t *testing.T) {
	mode := os.Getenv("WEFT_TEST_CRASH_MODE")
	if mode == "" {
		t.Skip("child-only helper; driven by TestWorkerLogCapture_CrashSubprocess")
	}
	logPath := os.Getenv("WEFT_TEST_CAPTURE_LOG")
	if _, err := startCapture(logPath); err != nil {
		os.Exit(3)
	}
	// An ordinary line with a secret: this proves write-time redaction still
	// applies to non-crash output.
	_, _ = os.Stdout.WriteString("ordinary token=" + crashChildSecret + "\n")
	// A persisted control acknowledges the collector's ordinary write/redaction
	// before the fatal path. Polling observes persistence; it does not create it.
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		data, readErr := os.ReadFile(logPath) // #nosec G703 -- Parent-owned private fixture path.
		if readErr == nil && strings.Contains(string(data), "ordinary token=[REDACTED]") {
			break
		}
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatal("persisted ordinary control missing")
		}
	}

	switch mode {
	case "quit":
		if err := syscall.Kill(os.Getpid(), syscall.SIGQUIT); err != nil {
			os.Exit(4)
		}
		select {} // fatal signal delivery, not a sleep, terminates this helper
	case "panic":
		panic("deliberate-crash-child-panic")
	}
	os.Exit(0)
}

// TestWorkerLogCapture_CrashSubprocess drives the child through each fatal mode
// and asserts the crash file captured what fd 2 alone could not.
func TestWorkerLogCapture_CrashSubprocess(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	cases := []struct {
		mode       string
		wantInFile []string
	}{
		{mode: "quit", wantInFile: []string{"SIGQUIT: quit", "goroutine "}},
		{mode: "panic", wantInFile: []string{"panic: deliberate-crash-child-panic", "goroutine "}},
	}

	for _, tc := range cases {
		t.Run(tc.mode, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			logPath := filepath.Join(runtimeLayoutForTest(t, home).Workers(), "crash-worker.log")

			cmd := exec.Command(exe, "-test.run=TestWorkerCrashCaptureChild")
			cmd.Env = captureV2Environment(
				"WEFT_TEST_CRASH_MODE="+tc.mode,
				"WEFT_TEST_CAPTURE_LOG="+logPath,
				"WEFT_API_TOKEN="+crashChildSecret,
			)
			out, err := cmd.CombinedOutput()
			// A crash is the expected outcome here: the child exits non-zero.
			if err == nil {
				t.Fatalf("expected the %s child to die; it exited cleanly:\n%s", tc.mode, out)
			}

			// Await the collector's sanitized and synced EOF receipt before reading.
			deadline := time.Now().Add(12 * time.Second)
			for {
				receipt, _ := os.ReadFile(logPath + logsink.CaptureReceiptSuffix)
				if bytes.Contains(receipt, []byte(`"crash":"complete"`)) {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("collector did not complete fatal capture: %s child=%s", receipt, out)
				}
				time.Sleep(5 * time.Millisecond)
			}
			// 1. The crash file exists and holds conservatively sanitized runtime output.
			crashRaw, err := os.ReadFile(logPath + ".crash")
			if err != nil {
				t.Fatalf("read crash file: %v (child output:\n%s)", err, out)
			}
			for _, want := range tc.wantInFile {
				if !strings.Contains(string(crashRaw), want) {
					t.Errorf("crash file missing %q:\n%s", want, crashRaw)
				}
			}

			// 2. Ordinary output is still redacted at write time.
			logRaw, err := os.ReadFile(logPath)
			if err != nil {
				t.Fatalf("read worker log: %v", err)
			}
			if strings.Contains(string(logRaw), crashChildSecret) {
				t.Errorf("secret leaked into the ordinary log:\n%s", logRaw)
			}
			if !strings.Contains(string(logRaw), "[REDACTED]") {
				t.Errorf("ordinary line was not redacted:\n%s", logRaw)
			}

			// 3. The crash dump is readable through the `weft worker logs` read
			// path (runWorkerLogs, called directly), after the log content.
			var buf bytes.Buffer
			workerLogsCmd.SetOut(&buf)
			t.Cleanup(func() { workerLogsCmd.SetOut(nil) })
			if err := runWorkerLogs(workerLogsCmd, "crash-worker", 200, testRuntimeInputs()); err != nil {
				t.Fatalf("runWorkerLogs: %v", err)
			}
			got := buf.String()
			if !strings.Contains(got, "goroutine ") {
				t.Errorf("`worker logs` output missing the goroutine dump:\n%s", got)
			}
			if strings.Contains(got, crashChildSecret) {
				t.Errorf("`worker logs` leaked the raw secret:\n%s", got)
			}
			headerAt := strings.Index(got, "crash output")
			if headerAt < 0 {
				t.Fatalf("`worker logs` output has no labelled crash section:\n%s", got)
			}
			if !strings.Contains(got[headerAt:], tc.wantInFile[0]) {
				t.Errorf("crash dump is not in the crash section:\n%s", got)
			}
			if strings.Index(got, "ordinary token=") > headerAt {
				t.Errorf("crash section precedes the ordinary log lines:\n%s", got)
			}
		})
	}
}
