//go:build darwin || linux

package privateadhoc

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestAPCapstone(t *testing.T) {
	binary := e2eutil.ResolveCapstoneBinary(t).Binary
	t.Run("private_remote", func(t *testing.T) { privateRemote(t, binary) })
	t.Run("inspection_discard", func(t *testing.T) { inspectionDiscard(t, binary) })
	t.Run("binding_recovery", func(t *testing.T) { bindingRecovery(t, binary) })
	t.Run("no_project_store", func(t *testing.T) { noProjectStore(t, binary) })
}

type recoveryList struct {
	Source      string `json:"source"`
	BindingScan string `json:"binding_scan"`
	Entries     []struct {
		ID          string `json:"workspace_id"`
		Run         string `json:"run_id"`
		Root        string `json:"root"`
		Digest      string `json:"record_digest"`
		Reclaimable bool   `json:"reclaimable"`
		Reason      string `json:"reason"`
	} `json:"entries"`
	Bindings []adhoclease.BindingRecoveryEntry `json:"retained_bindings"`
}

func (f *fixture) recovery(t *testing.T) recoveryList {
	t.Helper()
	var list recoveryList
	f.json(t, &list, "workspace", "recovery-list", "--root", f.root)
	if list.Source != f.root || list.Entries == nil {
		t.Fatalf("recovery-list did not describe the fixture source: %+v", list)
	}
	return list
}

func inspectionDiscard(t *testing.T, binary string) {
	f := newFixture(t, binary)
	base := f.git(t, f.root, "rev-parse", "HEAD")
	// Fail only the private store advertisement. A missing source remote
	// cannot exercise pre-engine recovery in an isolated workspace.
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	marker := filepath.Join(bin, "failed-advertisement")
	write(t, filepath.Join(bin, "git"), `#!/bin/sh
case " $* " in
  *" ls-remote --refs -- "*/private.git" ")
    touch `+shellQuote(marker)+`
    exit 128 ;;
esac
exec `+shellQuote(git)+` "$@"
`, 0700)
	f.env = append(e2eutil.WithoutEnv(f.env, "PATH"), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	task := f.task(t, "inspect pre-engine escalation")
	result := f.run(t, f.dispatch(task)...)
	run := result.terminal(t, "escalated", 3, "confirmed", "escalate")
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("private advertisement failure was not exercised: %v", err)
	}
	if !strings.Contains(result.out.String(), "external_effect=EXTERNAL_EFFECT_CHECK_UNAVAILABLE ") {
		t.Fatal("dispatch did not escalate at the external-effect boundary")
	}
	assertAbsent(t, filepath.Join(f.evidence, "engine-environment"))
	before := f.recovery(t)
	if len(before.Entries) != 1 {
		t.Fatalf("want one retained inspection workspace, got %+v", before.Entries)
	}
	entry := before.Entries[0]
	if entry.Run != run || entry.ID == "" || entry.Digest == "" || entry.Reclaimable {
		t.Fatalf("invalid retained workspace entry: %+v", entry)
	}
	if _, err := os.Stat(entry.Root); err != nil {
		t.Fatal(err)
	}
	const reason = "finished inspecting the failed baseline"
	var receipt adhoclease.WorkspaceDiscardResult
	f.json(t, &receipt, "workspace", "recovery-discard", entry.ID, "--root", f.root,
		"--expected-record", entry.Digest, "--reason", reason)
	if !strings.HasPrefix(entry.Reason, "inspection-only:") || !strings.Contains(entry.Reason, "recovery-discard") {
		t.Fatalf("recovery-list inspection guidance: %q", entry.Reason)
	}
	if !receipt.Discarded || receipt.WorkspaceID != entry.ID || !receipt.BranchRetained ||
		receipt.Receipt.OperationID == "" || receipt.Receipt.RunID != run || receipt.Receipt.Kind != "reconcile" {
		t.Fatalf("invalid discard receipt: %+v", receipt)
	}
	assertAbsent(t, entry.Root)
	assertAbsent(t, filepath.Dir(entry.Root))
	if after := f.recovery(t); len(after.Entries) != 0 {
		t.Fatalf("discarded workspace still listed: %+v", after.Entries)
	}
	if slices.Contains(strings.Split(f.git(t, f.root, "worktree", "list", "--porcelain"), "\n"), "worktree "+entry.Root) ||
		f.git(t, f.root, "rev-parse", "--verify", receipt.Branch) != base {
		t.Fatal("discard retained the worktree registration or dropped its branch")
	}
	payload := operationValue(t, f.confirmedAudit(t, receipt.Receipt), "reconcile")
	var audit struct {
		Action      string `json:"action"`
		Actor       string `json:"actor"`
		WorkspaceID string `json:"workspace_id"`
		Digest      string `json:"record_digest"`
		Reason      string `json:"reason"`
	}
	if err := json.Unmarshal(payload, &audit); err != nil || audit.Action != "discard_inspection_workspace" ||
		!strings.HasPrefix(audit.Actor, "uid:") || audit.WorkspaceID != entry.ID || audit.Digest != entry.Digest || audit.Reason != reason {
		t.Fatalf("discard audit fields differ from the operator request: %+v (%v)", audit, err)
	}
}

// operationValue returns the value inside a stored operation's versioned
// envelope, checking that the envelope names the expected kind.
func operationValue(t *testing.T, payload []byte, kind string) []byte {
	t.Helper()
	var envelope struct {
		Version int             `json:"version"`
		Kind    string          `json:"kind"`
		Value   json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil || envelope.Version != 1 || envelope.Kind != kind || len(envelope.Value) == 0 {
		t.Fatalf("stored operation envelope version=%d kind=%q, want 1 %q: %v", envelope.Version, envelope.Kind, kind, err)
	}
	return envelope.Value
}

// No shipped command exposes adhoc_operations rows, so the audit and
// dispatcher-identity checks read the daemon store directly.
func (f *fixture) confirmedAudit(t *testing.T, receipt adhoclease.Receipt) []byte {
	t.Helper()
	db := e2eutil.OpenCapstoneDBReadOnly(t, f.daemonDB())
	var payload, savedReceipt []byte
	var state, created, confirmed string
	err := db.QueryRowContext(t.Context(), `SELECT payload,receipt,state,created_at,confirmed_at FROM adhoc_operations
WHERE operation_id=? AND run_id=? AND kind=?`, receipt.OperationID, receipt.RunID, receipt.Kind).
		Scan(&payload, &savedReceipt, &state, &created, &confirmed)
	if err != nil || state != "confirmed" || created == "" || confirmed == "" {
		t.Fatalf("audit row state=%q created=%q confirmed=%q: %v", state, created, confirmed, err)
	}
	var stored adhoclease.Receipt
	if err := json.Unmarshal(savedReceipt, &stored); err != nil || stored != receipt {
		t.Fatalf("audit receipt differs from CLI receipt: %+v (%v)", stored, err)
	}
	return payload
}

func bindingRecovery(t *testing.T, binary string) {
	if runtime.GOOS == "linux" && os.Geteuid() != 0 {
		t.Skip("dispatcher identity recovery requires a privileged Linux process view")
	}
	f := newFixture(t, binary)
	task := f.task(t, "resume interrupted task")
	run, dispatcherPID := f.interrupt(t, task)
	list := f.recovery(t)
	if list.BindingScan != "complete" || len(list.Bindings) != 1 {
		t.Fatalf("recovery-list did not expose one retained binding: scan=%q bindings=%+v", list.BindingScan, list.Bindings)
	}
	binding := list.Bindings[0]
	if binding.Task != task || binding.Run != run || binding.ID == "" || binding.Digest == "" || binding.Phase == "" {
		t.Fatalf("invalid retained binding: %+v", binding)
	}
	f.checkDispatcherIdentity(t, binding, dispatcherPID)
	before := f.policy(t, task)
	const reason = "settle interrupted dispatch"
	var result adhoclease.BindingRecoveryResult
	f.json(t, &result, "adhoc", "recover-binding", binding.ID, "--root", f.root,
		"--expected-record", binding.Digest, "--reason", reason, "--json")
	if result.BindingID != binding.ID || result.RunID != run || result.IssuerEpoch != binding.Epoch ||
		result.State != "confirmed" || !result.GuardAbsent || result.Receipt.OperationID == "" || result.Receipt.RunID != run {
		t.Fatalf("invalid binding recovery receipt: %+v", result)
	}
	f.confirmedAudit(t, result.Receipt)
	if after := f.recovery(t); after.BindingScan != "complete" || len(after.Bindings) != 0 {
		t.Fatalf("settled binding still listed: scan=%q bindings=%+v", after.BindingScan, after.Bindings)
	}
	if after := f.policy(t, task); after != before {
		t.Fatalf("binding recovery changed task policy: before=%+v after=%+v", before, after)
	}
	if before.ClaimedBy != "" {
		r := f.run(t, "tasks", "release", task, "--agent-id", before.ClaimedBy, "--reason", reason)
		if r.err != nil {
			t.Fatal(r.diagnostic())
		}
	}
	f.complete(t, task, f.run(t, f.dispatch(task)...))
}

func (f *fixture) checkDispatcherIdentity(t *testing.T, binding adhoclease.BindingRecoveryEntry, pid int) {
	t.Helper()
	db := e2eutil.OpenCapstoneDBReadOnly(t, f.daemonDB())
	var payload []byte
	if err := db.QueryRowContext(t.Context(), `SELECT payload FROM adhoc_operations
WHERE run_id=? AND kind='dispatcher_identity' AND state='confirmed'`, binding.Run).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	payload = operationValue(t, payload, "dispatcher_identity")
	var identity struct {
		Binding string `json:"binding_id"`
		PID     int    `json:"pid"`
		Birth   string `json:"birth"`
	}
	if err := json.Unmarshal(payload, &identity); err != nil || identity.Binding != binding.ID || identity.PID != pid || identity.Birth == "" {
		t.Fatalf("missing dispatcher identity for interrupted binding: %+v (%v)", identity, err)
	}
}

func (f *fixture) interrupt(t *testing.T, task string) (string, int) {
	t.Helper()
	fifo := filepath.Join(f.evidence, "interrupt")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	result := &cliResult{}
	cmd := f.command(ctx, result, f.dispatch(task)...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	probe := procidentity.ExecutionProbe{}
	var engine execproc.ProcessIdentity
	joined := false
	defer func() {
		if !joined {
			_ = cmd.Process.Signal(os.Interrupt)
			<-done
		}
		if t.Failed() && engine.PID > 1 {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if err := probe.SignalOwned(ctx, engine); err != nil && !errors.Is(err, syscall.ESRCH) {
				t.Errorf("clean up fixture engine by birth identity: %v", err)
			}
		}
	}()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	ready := filepath.Join(f.evidence, "ready")
	for engine.PID == 0 {
		select {
		case result.err = <-done:
			joined = true
			t.Fatalf("dispatch exited before the engine readiness boundary: %s", result.diagnostic())
		case <-ctx.Done():
			t.Fatal("engine did not reach the interrupt barrier")
		case <-ticker.C:
			raw, err := os.ReadFile(ready) // #nosec G703 -- the engine readiness file under the fixture's evidence directory.
			if errors.Is(err, os.ErrNotExist) || err == nil && !strings.HasSuffix(string(raw), "\n") {
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
			if err != nil || pid <= 1 {
				t.Fatalf("invalid engine readiness PID: %q", raw)
			}
			engine, err = probe.Capture(ctx, pid)
			if err != nil || engine.Birth == "" || engine.ParentPID != cmd.Process.Pid {
				t.Fatalf("native probe could not verify the held engine: %+v, %v", engine, err)
			}
		}
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	result.err = <-done
	joined = true
	run := result.terminal(t, "interrupted", 130, "none", "")
	if err := os.Remove(fifo); err != nil { // #nosec G703 -- the interrupt FIFO this test created under its evidence directory.
		t.Fatal(err)
	}
	return run, cmd.Process.Pid
}
