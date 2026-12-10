package sqlite

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
)

// The core companion carries eight real controllers. These pipes coordinate
// test phases only; its lease calls still use the real host decoder adapter.
type hardeningRecoveryLoad struct {
	output    *os.File
	reader    *transport.Reader
	writer    *transport.Writer
	done      chan error
	joined    bool
	root      string
	deadlines []time.Time
}

func hardeningStartRecoveryLoad(t *testing.T, root string) *hardeningRecoveryLoad {
	t.Helper()
	files, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = files.Close() }() // Owned directory handle; file operation errors are checked.
	log, err := files.Create("recovery-load.log")
	if err != nil {
		t.Fatal(err)
	}
	input, commands, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	events, output, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	//nolint:gosec // G702: parent builds, race-verifies, hashes and warms this private core test binary.
	cmd := exec.Command(os.Getenv("GO_WORKER_HARDENING_CORE_BINARY"), "-test.run=^TestWorkerHardeningRenewalCompanion$", "-test.count=1", "-test.v")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GO_WORKER_HARDENING_CASE=B/RecoveryLoad", "GO_WORKER_HARDENING_RECEIPT="+filepath.Join(root, "recovery-load-receipt.json"))
	cmd.ExtraFiles = []*os.File{input, output}
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = input.Close()  // The child owns its duplicate after Start.
	_ = output.Close() // The child owns its duplicate after Start.
	c := &hardeningRecoveryLoad{output: events, reader: transport.NewReader(events), writer: transport.NewWriter(commands), done: make(chan error, 1), root: root}
	go func() { c.done <- cmd.Wait() }()
	t.Cleanup(func() {
		if !c.joined {
			_ = c.writer.WriteFrame("finish") // Best-effort graceful release of this test's own worker load.
			select {
			case <-c.done:
			case <-time.After(90 * time.Second):
				_ = cmd.Process.Kill()
				<-c.done
			}
		} // Kill only this test's child if its graceful-shutdown watchdog expires.
		_ = commands.Close()
		_ = events.Close()
		_ = log.Close() // Best-effort owned descriptor cleanup.
		c.logPhases(t)
	})
	c.event(t, "ready")
	return c
}
func (c *hardeningRecoveryLoad) event(t *testing.T, want string) {
	t.Helper()
	// Hang watchdog only. The core publishes after a sealed eight-worker ledger.
	if err := c.output.SetReadDeadline(time.Now().Add(90 * time.Second)); err != nil {
		t.Fatal(err)
	}
	raw, err := c.reader.ReadFrame()
	var got struct {
		Kind      string
		Deadlines []time.Time
	}
	if err != nil || json.Unmarshal(raw, &got) != nil || got.Kind != want || len(got.Deadlines) != 8 {
		t.Fatalf("recovery load event %s: %v %s\n%s", want, err, raw, c.diagnostic())
	}
	c.deadlines = got.Deadlines
}
func (c *hardeningRecoveryLoad) checkpoint(t *testing.T) {
	t.Helper()
	if err := c.writer.WriteFrame("checkpoint"); err != nil {
		t.Fatal(err)
	}
	c.event(t, "checkpoint")
}
func (c *hardeningRecoveryLoad) finish(t *testing.T) {
	t.Helper()
	if err := c.writer.WriteFrame("finish"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-c.done:
		c.joined = true
		if err != nil {
			t.Fatalf("eight-worker recovery load failed: %v\n%s", err, c.diagnostic())
		}
	case <-time.After(90 * time.Second):
		t.Fatal("hang watchdog: recovery load did not join")
	}
	files, err := os.OpenRoot(c.root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = files.Close() }() // Preserve the receipt read result.
	raw, err := files.ReadFile("recovery-load-receipt.json")
	var receipt struct {
		Arm, Evidence, Store         string
		Workers, Completed, Renewals int
	}
	if err != nil || json.Unmarshal(raw, &receipt) != nil || receipt.Arm != "B/RecoveryLoad" || receipt.Evidence != "Composed" || receipt.Workers != 8 || receipt.Completed != 8 || receipt.Renewals < 24 || receipt.Store != filepath.Join(c.root, ".weft", "sdlc.db") {
		t.Fatalf("missing eight-worker recovery completion receipt: %v", err)
	}
	t.Logf("arm=B evidence=Composed workers=8 completed=8 renewals=%d", receipt.Renewals)
}
func (c *hardeningRecoveryLoad) readLog() ([]byte, error) {
	files, err := os.OpenRoot(c.root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = files.Close() }() // Diagnostic path only.
	return files.ReadFile("recovery-load.log")
}

func (c *hardeningRecoveryLoad) logPhases(t *testing.T) {
	t.Helper()
	raw, err := c.readLog()
	if err != nil {
		t.Logf("recovery load phase log unavailable: %v", err)
		return
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		if _, phase, ok := strings.Cut(line, "WH_PHASE "); ok {
			t.Log("WH_PHASE " + phase)
		}
	}
}

func (c *hardeningRecoveryLoad) diagnostic() string {
	raw, err := c.readLog()
	if err != nil {
		return fmt.Sprint(err)
	}
	if len(raw) > 64<<10 {
		raw = raw[len(raw)-(64<<10):]
	}
	return string(raw)
}
