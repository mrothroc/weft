//go:build darwin || linux

package processtest

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/reconcile"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/reconciliation"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

// Use a fake cloud declaration with the staged stdio handlers so the owner
// checks the signed reserve against real fixture data, without network access.
func TestReconcileApplyCloudTrustedOwnerProcess(t *testing.T) {
	f, args, ids := readyBatch(t)
	db, err := sql.Open("sqlite", filepath.Join(f.root, ".weft", "sdlc.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec("UPDATE tasks SET status='cancelled' WHERE id=?", ids[1])
	closeBatchDB(t, db)
	if err != nil {
		t.Fatal(err)
	}

	const dir = ".weft/plugins/weft-local"
	staged := cliartifact.RepositoryPath("internal/plugin/bundled/staged/weft-local")
	if err := os.CopyFS(filepath.Join(f.root, dir), os.DirFS(staged)); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(staged, "plugin.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	manifest := string(raw)
	for _, capability := range []string{daemonproto.CapabilityReconcile, daemonproto.CapabilityReconcileRuntime, daemonproto.CapabilityReconcileActions, "daemon:worker-lifecycle"} {
		prefix := "- name: " + capability + "\n        category: worker\n        trust: "
		if strings.Count(manifest, prefix+"local") != 1 {
			t.Fatalf("missing unique declaration for %s", capability)
		}
		manifest = strings.Replace(manifest, prefix+"local", prefix+"cloud", 1)
	}

	// Reuse the existing shared cmd/weft build for process tests.
	host := landCLIHost(t)
	runtimeDir := runtimeenv.NewRuntimeRoot(t)
	run := func(declaration string) []byte {
		t.Helper()
		f.write(t, dir+"/plugin.yaml", declaration, 0600)
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, host, append(args, "--apply")...)
		cmd.Dir = f.root
		cmd.Env = runtimeenv.WorkerEnv([]string{
			"HOME=" + f.home, "PATH=/usr/bin:/bin", "WEFT_NO_KEYCHAIN=1",
			"WEFT_RUNTIME_DIR=" + runtimeDir,
			"WEFT_BUNDLED_PLUGIN_CACHE=" + filepath.Join(f.home, "bundle"),
		})
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 || !json.Valid(out) {
			t.Fatalf("apply: %v %s %s", err, out, stderr.String())
		}
		return out
	}
	// A bundled fallback would admit the task even with this declaration removed.
	unsupported := run(strings.Replace(manifest, daemonproto.CapabilityReconcileActions, "daemon:fixture-disabled", 1))
	var refusal struct{ Reason, Diagnostic string }
	if err := json.Unmarshal(unsupported, &refusal); err != nil || refusal.Reason != "actions_unsupported" || !strings.Contains(refusal.Diagnostic, "cloud") {
		t.Fatalf("wrong owner or diagnostic: %s", unsupported)
	}

	// No HEAD means provisioning stops after admission, before engine execution.
	out := run(manifest)
	var report struct{ Actions []reconciliation.Outcome }
	if err := json.Unmarshal(out, &report); err != nil {
		t.Fatal(err)
	}
	var action reconciliation.Outcome
	for _, row := range report.Actions {
		if row.Subject == nil {
			continue
		}
		if action.Subject != nil || row.Subject.ID != ids[0] || row.Status != reconcile.Failed ||
			!strings.Contains(row.Diagnostic, "WORKSPACE_FAILURE") || row.RunID == "" ||
			!strings.HasPrefix(row.AdmissionKey, "reconcile:v1:") {
			t.Fatalf("unexpected action: %s", out)
		}
		action = row
	}
	if action.Subject == nil {
		t.Fatalf("no task admission: %s", out)
	}
	path := filepath.Join(f.root, ".weft", "daemon.db")
	journal, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer closeBatchDB(t, journal)
	var count int
	var key string
	if err := journal.QueryRow("SELECT count(*) OVER (), operation_key FROM dispatch_admissions").Scan(&count, &key); err != nil || count != 1 || key != action.AdmissionKey {
		t.Fatalf("admissions=%d key=%q err=%v", count, key, err)
	}
	record, err := admissionstore.New(path).ParkedAdmission(t.Context(), action.RunID, true)
	if err != nil {
		t.Fatal(err)
	}
	var frozen struct{ Input dispatch.DispatchInput }
	if err := json.Unmarshal(record.FrozenRequest, &frozen); err != nil {
		t.Fatal(err)
	}
	if record.Run.Placement != "adhoc" || frozen.Input.Placement != "adhoc" || frozen.Input.TaskID != ids[0] || frozen.Input.Reconcile == nil {
		t.Fatalf("wrong ad hoc admission for %s", action.RunID)
	}
}
