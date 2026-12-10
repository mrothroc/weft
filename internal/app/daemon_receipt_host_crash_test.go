package app

import (
	"bufio"
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// TestReceiptHostCrashProcess is the isolated host child. The provider is closed
// after delivering the committed reply, before the host can acknowledge it. This
// also guarantees that killing this host leaves no orphan provider subprocess.
func TestReceiptHostCrashProcess(t *testing.T) {
	root, path := os.Getenv("WEFT_TEST_RECEIPT_HOST_ROOT"), os.Getenv("WEFT_TEST_RECEIPT_PROVIDER_DB")
	if root == "" {
		return
	}
	provider := journalAppProviderAt(t, root, path)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	tr := &journalAppTransport{provider: provider, store: &journalProviderStore{db: db}}
	tr.afterQueueCommit = func() {
		if err = provider.transport.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err = fmt.Fprintln(os.Stdout, "provider-committed-before-host-ack"); err != nil {
			t.Fatal(err)
		}
		// Read is an explicit crash barrier, not a time-selected race. The parent
		// holds stdin open until it has inspected durable facts and killed this host.
		var one [1]byte
		if _, err = io.ReadFull(os.Stdin, one[:]); err != nil {
			t.Fatal(err)
		}
		t.Fatal("host crash barrier was released without a kill")
	}
	tool, _ := journalAppBindings(t, root, tr)
	_, _ = receiptRetry(t, tool.ForegroundDispatchService(nil), false)
	t.Fatal("host crash boundary was not reached")
}

func TestReceiptAcceptanceSurvivesHostProcessKill(t *testing.T) {
	root := characterizationAppIsolation(t)
	provider, store := journalAppProvider(t, root)
	var path string
	if err := store.DB().QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path); err != nil {
		t.Fatal(err)
	}
	if err := provider.transport.Close(); err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "-test.run=^TestReceiptHostCrashProcess$")
	cmd.Env = append(os.Environ(), "HOME="+t.TempDir(), "WEFT_HOME="+t.TempDir(), "TMPDIR="+t.TempDir(), "WEFT_TEST_RECEIPT_HOST_ROOT="+root, "WEFT_TEST_RECEIPT_PROVIDER_DB="+path)
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close() }()
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	// Child diagnostics stay private; protocol assertions below never echo them.
	diagnostics, err := os.CreateTemp(t.TempDir(), "host-diagnostics-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = diagnostics.Close() }()
	cmd.Stderr = diagnostics
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	barrier := make(chan bool, 1)
	go func() {
		line, e := bufio.NewReader(output).ReadString('\n')
		barrier <- e == nil && line == "provider-committed-before-host-ack\n"
	}()
	select {
	case ready := <-barrier:
		if !ready {
			t.Fatal("host child did not reach committed transaction barrier")
		}
	case <-ctx.Done():
		t.Fatal("host child timed out before commit barrier")
	}
	host, err := sql.Open("sqlite", filepath.Join(root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = host.Close() }()
	var run string
	if err = host.QueryRow("SELECT run_id FROM dispatch_admissions").Scan(&run); err != nil {
		t.Fatal(err)
	}
	receiptCount(t, store.DB(), "SELECT count(*) FROM task_queue", 1)
	receiptCount(t, store.DB(), "SELECT count(*) FROM dispatch_lifecycle_receipts WHERE effect_kind='acceptance' AND run_id=?", 1, run)
	receiptCount(t, host, "SELECT count(*) FROM dispatch_provider_evidence WHERE kind='acceptance'", 0)
	receiptCount(t, host, "SELECT count(*) FROM dispatch_enqueue_attempts WHERE outcome='pending'", 1)
	if err = cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err = cmd.Wait(); err == nil {
		t.Fatal("host was not killed")
	}
	fresh := journalAppProviderAt(t, root, path)
	tr := &journalAppTransport{provider: fresh, store: store}
	tool, _ := journalAppBindings(t, root, tr)
	accepted, err := receiptRetry(t, tool.ForegroundDispatchService(nil), false)
	if err != nil || accepted != run || tr.calls != 0 {
		t.Fatal("killed-host acceptance did not reconcile read-only")
	}
	journalAssertAcceptedEvidence(t, root, run)
	receiptCount(t, store.DB(), "SELECT count(*) FROM task_queue", 1)
	receiptCount(t, store.DB(), "SELECT count(*) FROM dispatch_lifecycle_receipts WHERE effect_kind='acceptance'", 1)
}
