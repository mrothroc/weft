//go:build unix

package capstones

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

func assertASReceiptRedispatchClaim(t *testing.T, f *asFixture, taskID, response string) {
	t.Helper()
	var out struct {
		RunID        string `json:"run_id"`
		AdmissionKey string `json:"admission_key"`
		SessionID    string `json:"session_id"`
	}
	if err := json.Unmarshal([]byte(response), &out); err != nil {
		t.Fatal(err)
	}
	view, err := admissionstore.New(filepath.Join(f.cli.Root, ".weft", "daemon.db")).InspectRecovery(t.Context(), admissionstore.RecoverySelector{Key: out.AdmissionKey, RunID: out.RunID}, "test")
	if err != nil {
		t.Fatal(err)
	}
	effect, ok := view.Submission.Effects["reopen"]
	var command daemonproto.DispatchLifecycleCommand
	if err = json.Unmarshal(effect.Command, &command); err != nil {
		t.Fatal(err)
	}
	// Open, read and apply: the durable reopen command and provider receipt attest the frozen claimant even after adoption.
	if !ok || effect.State != "ack" || command.Kind != "reopen" || command.Actor == nil || *command.Actor != "daemon:redispatch" {
		t.Fatal("durable reopen claimant is not daemon:redispatch")
	}
	var raw []byte
	if err = f.db.QueryRow(`SELECT receipt FROM dispatch_lifecycle_receipts WHERE run_id=? AND effect_kind='reopen' AND effect_id=?`, out.RunID, effect.ID).Scan(&raw); err != nil {
		t.Fatalf("durable provider reopen receipt missing: %v", err)
	}
	receipt, err := daemonproto.DecodeDispatchLifecycleReceipt(raw)
	if err != nil {
		t.Fatal(err)
	}
	if view.Submission.Provider == nil {
		t.Fatal("provider binding missing")
	}
	digest, err := daemonproto.DispatchLifecycleCommandDigest(view.Submission.Provider.Binding, command)
	if err != nil {
		t.Fatal(err)
	}
	if receipt.Binding != view.Submission.Provider.Binding || receipt.Kind != "reopen" || receipt.CommandDigest != digest || receipt.CommandDigest != effect.Digest {
		t.Fatal("reopen receipt does not attest frozen claimant/binding")
	}
	got := f.claim(t, taskID)
	if got == "daemon:redispatch" {
		return
	}
	var exact int
	err = f.db.QueryRow(`SELECT count(*) FROM task_queue q JOIN work_sessions w ON w.id=?
 WHERE q.task_id=? AND q.run_id=? AND q.status='leased' AND q.leased_by=? AND q.lease_generation>0
 AND w.task_id=q.task_id AND w.status='active'
 AND json_extract(w.metadata_json,'$.lease_worker_id')=q.leased_by
 AND json_extract(w.metadata_json,'$.lease_queue_row_id')=q.id
 AND json_extract(w.metadata_json,'$.lease_generation')=CAST(q.lease_generation AS TEXT)
 AND json_extract(w.metadata_json,'$.lease_root')=q.project_root`, out.SessionID, taskID, out.RunID, got).Scan(&exact)
	if err != nil {
		t.Fatal(err)
	}
	// Exclusive preliminary ownership (AC8): only the exact authenticated successor lease may replace the sentinel claimant.
	if got == "" || exact != 1 {
		t.Fatalf("post-redispatch claimant %q lacks the exact successor lease/session proof", got)
	}
}
