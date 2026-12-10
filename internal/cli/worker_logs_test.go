package cli

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/internal/redaction"

	"wefthq.dev/weft/internal/worker/logsink"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
)

// TestWorkerLogsTailsRedactedSink is the acceptance-criteria test for the read
// side: `weft worker logs <id>` returns the tail of a headless worker's sink
// file, and a secret written to the sink is [REDACTED] in what the command
// prints (the file was redacted at capture time).
func TestWorkerLogsTailsRedactedSink(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	home := t.TempDir()
	t.Setenv("HOME", home)

	base := runtimeLayoutForTest(t, home).Workers()
	logPath := filepath.Join(base, "worker-xyz.log")

	// Write a redacted sink exactly as the headless worker would.
	secret := "at-supersecret0123456789abcdef0123"
	red := logsink.NewRedactor([]string{secret})
	sink, err := logsink.Open(logPath, logsink.Options{CaptureInventory: &redaction.Inventory{}, Redactor: red, MaxAge: 0})
	if err != nil {
		t.Fatalf("Open sink: %v", err)
	}
	if _, err := sink.Write([]byte("worker starting\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := sink.Write([]byte("token=" + secret + " leaked\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := sink.Write([]byte("worker done\n")); err != nil {
		t.Fatal(err)
	}
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}

	// Record a runtime registry entry so the command resolves the path via it.
	reg, err := runtimeregistry.NewAt(base)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Write(runtimeregistry.Entry{
		WorkerID: "worker-xyz",
		PID:      os.Getpid(),
		Mode:     runtimeregistry.ModeHeadless,
		LogPath:  logPath,
	}); err != nil {
		t.Fatalf("registry Write: %v", err)
	}

	var out bytes.Buffer
	cmd := workerLogsCmd
	cmd.SetOut(&out)
	if err := runWorkerLogs(cmd, "worker-xyz", 100, testRuntimeInputs()); err != nil {
		t.Fatalf("runWorkerLogs: %v", err)
	}

	got := out.String()
	if strings.Contains(got, secret) {
		t.Errorf("secret leaked in `worker logs` output:\n%s", got)
	}
	if !strings.Contains(got, "[REDACTED]") {
		t.Errorf("expected [REDACTED] in output, got:\n%s", got)
	}
	if !strings.Contains(got, "worker starting") || !strings.Contains(got, "worker done") {
		t.Errorf("expected tailed log lines, got:\n%s", got)
	}
}

// TestWorkerLogsRejectsTraversalID pins the CLI surface: a traversal worker id
// is refused with the named error text and the traversal target is never read.
func TestWorkerLogsRejectsTraversalID(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	layout := runtimeLayoutForTest(t, home)

	// Place a file exactly where "../x" would resolve from the workers
	// directory (the runtime root) and prove its sentinel never reaches the CLI.
	outside := filepath.Join(layout.Root, "x.log")
	sentinel := "cli-traversal-sentinel-0123456789"
	if err := os.MkdirAll(filepath.Dir(outside), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outside, []byte(sentinel+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	workerLogsCmd.SetOut(&out)
	err := runWorkerLogs(workerLogsCmd, "../x", 10, testRuntimeInputs())
	if err == nil {
		t.Fatal("expected a named refusal for a traversal worker id")
	}
	if !strings.Contains(err.Error(), "invalid worker id") {
		t.Errorf("error %v does not carry the named refusal", err)
	}
	if !strings.Contains(err.Error(), strconv.Quote("../x")) {
		t.Errorf("error %v does not name the worker id", err)
	}
	if strings.Contains(out.String(), sentinel) || strings.Contains(err.Error(), sentinel) {
		t.Errorf("traversal target was read: out=%q err=%v", out.String(), err)
	}
}

func TestWorkerLogsMissingWorkerIsActionable(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	t.Setenv("HOME", t.TempDir())
	err := runWorkerLogs(workerLogsCmd, "nope", 10, testRuntimeInputs())
	if err == nil {
		t.Fatal("expected error for missing worker log")
	}
	if !strings.Contains(err.Error(), "no log for worker") {
		t.Errorf("expected actionable message, got %v", err)
	}
}

func TestWorkerLogsRespectsLineCount(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	base := runtimeLayoutForTest(t, home).Workers()
	logPath := filepath.Join(base, "w2.log")
	sink, err := logsink.Open(logPath, logsink.Options{CaptureInventory: &redaction.Inventory{}, Redactor: logsink.NewRedactor(nil), MaxAge: 0})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		if _, err := sink.Write([]byte("row\n")); err != nil {
			t.Fatal(err)
		}
	}
	_ = sink.Close()

	var out bytes.Buffer
	workerLogsCmd.SetOut(&out)
	if err := runWorkerLogs(workerLogsCmd, "w2", 3, testRuntimeInputs()); err != nil {
		t.Fatalf("runWorkerLogs: %v", err)
	}
	if n := strings.Count(out.String(), "row"); n != 3 {
		t.Errorf("expected 3 tailed lines, got %d:\n%s", n, out.String())
	}
}

func TestWorkerLogsErrorRenderingDoesNotExposeCurrentSecret(t *testing.T) {
	if os.Getenv("WEFT_READER_ERROR_PROBE") != "1" {
		inputs := b1ProcessInputs(t)
		t.Parallel()
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		child := b1WorkerCommand(ctx, self, inputs, b1ReaderError, "-test.run=^TestWorkerLogsErrorRenderingDoesNotExposeCurrentSecret$")
		child.Env = append(child.Env, "WEFT_READER_ERROR_PROBE=1")
		if out, err := child.CombinedOutput(); err != nil {
			t.Fatalf("reader error process: %v %s", err, out)
		}
		return
	}

	t.Setenv("WEFT_RUNTIME_DIR", "")
	t.Setenv("HOME", t.TempDir())
	secret := "vwxmnopqrstuvwxy"
	t.Setenv("WEFT_API_TOKEN", secret)
	err := runWorkerLogs(workerLogsCmd, secret, 10, testRuntimeInputs())
	if err == nil || strings.Contains(err.Error(), "vwxmnopq") || strings.Contains(err.Error(), "rstuvwxy") {
		t.Fatalf("worker logs error reintroduced configured value: %v", err)
	}
}

func cleanLogFixtureEnv() []string {
	keys := map[string]bool{}
	for _, key := range redaction.EnvKeys() {
		keys[key] = true
	}
	var env []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if !keys[key] && key != "WEFT_RUNTIME_DIR" {
			env = append(env, entry)
		}
	}
	return env
}

func freshWorkerLogReaderProbe(t *testing.T, flag, test string) bool {
	t.Helper()
	if os.Getenv(flag) == "1" {
		return false
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, self, "-test.run=^"+test+"$")
	child.Env = append(cleanLogFixtureEnv(), flag+"=1")
	if out, err := child.CombinedOutput(); err != nil {
		t.Fatalf("fresh reader probe: %v %s", err, out)
	}
	return true
}
