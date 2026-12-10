package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

func TestDispatchRecoveryCommandRegistered(t *testing.T) {
	cmd, _, err := rootCmd.Find([]string{"dispatch-recovery", "inspect"})
	if err != nil || cmd == rootCmd || cmd.Name() != "inspect" {
		t.Fatalf("supported recovery missing: %v %v", cmd, err)
	}
	if !appInitSkipped(cmd) {
		t.Fatal("host journal recovery must not boot provider app")
	}
}

func TestDispatchRecoveryCLIInspectBeginComplete(t *testing.T) {
	root := t.TempDir()
	journal := admissionstore.New(filepath.Join(root, ".weft", "daemon.db"))
	record, _, err := journal.Resolve(t.Context(), admissionstore.Candidate{Scope: "scope", Kind: "enqueue", Key: "key", Digest: "digest", Placement: "pool", FrozenRequest: []byte(`{}`)}, func() string { return "run" })
	if err != nil {
		t.Fatal(err)
	}
	if _, err = journal.SealUnused(t.Context(), record); err != nil {
		t.Fatal(err)
	}
	effect, _, err := journal.GrantEffect(t.Context(), record, 0, "abandon", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	invoke := func(action string, extra ...string) (admissionstore.RecoveryView, error) {
		command := newDispatchRecoveryCommand()
		var out bytes.Buffer
		command.SetOut(&out)
		command.SetErr(&out)
		args := []string{action, "--root", root, "--admission-key", "key", "--run-id", "run", "--actor", "cli-operator"}
		command.SetArgs(append(args, extra...))
		err := command.ExecuteContext(t.Context())
		var view admissionstore.RecoveryView
		if err == nil {
			if e := json.Unmarshal(out.Bytes(), &view); e != nil {
				t.Fatalf("invalid CLI JSON: %v: %s", e, out.String())
			}
		}
		return view, err
	}
	inspected, err := invoke("inspect")
	if err != nil {
		t.Fatal(err)
	}

	earlyFile := filepath.Join(root, "unbegun-evidence.json")
	if err = os.WriteFile(earlyFile, []byte(`{"version":1,"recovery_id":"unbegun","generation":0}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = invoke("complete", "--recovery-id", "unbegun", "--evidence-file", earlyFile); err == nil {
		t.Fatal("CLI complete without begin was accepted")
	}
	started, err := invoke("begin", "--expected-plan", inspected.Plan)
	if err != nil {
		t.Fatal(err)
	}
	evidence := admissionstore.RecoveryEvidence{Version: 1, RecoveryID: started.Submission.RecoveryID, Generation: started.Submission.Generation, Plan: started.Plan, Reason: "provider effect verified", ClientsStopped: true, RequestsDrained: true, Reference: "manual provider inspection", Effects: map[string]admissionstore.RecoveryFact{"abandon": {ID: effect.ID, Digest: effect.Digest, Result: "applied"}}}
	file := filepath.Join(root, "evidence.json")
	raw, err := json.Marshal(evidence)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}

	stale := evidence
	stale.Generation++
	staleRaw, err := json.Marshal(stale)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(file, staleRaw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = invoke("complete", "--recovery-id", evidence.RecoveryID, "--evidence-file", file); err == nil {
		t.Fatal("CLI stale generation was accepted")
	}
	if err = os.WriteFile(file, append(raw[:len(raw)-1], []byte(`,"unexpected":true}`)...), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = invoke("complete", "--recovery-id", evidence.RecoveryID, "--evidence-file", file); err == nil {
		t.Fatal("CLI malformed evidence was accepted")
	}
	raw, err = json.Marshal(evidence)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
	done, err := invoke("complete", "--recovery-id", evidence.RecoveryID, "--evidence-file", file)
	if err != nil || !done.Submission.Compensated() {
		t.Fatalf("CLI cannot recover: %v %+v", err, done)
	}
	if len(done.Audit) != 3 || done.Audit[0].Actor != "cli-operator" || len(done.Audit[2].Evidence) == 0 {
		t.Fatalf("actor/evidence audit incomplete: %+v", done.Audit)
	}
	if _, err = invoke("complete", "--recovery-id", evidence.RecoveryID, "--evidence-file", file); err != nil {
		t.Fatalf("identical completion not idempotent: %v", err)
	}
}

func TestDispatchRecoveryBeginRequiresExpectedPlan(t *testing.T) {
	root := t.TempDir()
	command := newDispatchRecoveryCommand()
	command.SetArgs([]string{"begin", "--root", root, "--admission-key", "key", "--run-id", "run", "--actor", "operator"})
	e := command.ExecuteContext(t.Context())
	if e == nil || !strings.Contains(e.Error(), "--expected-plan is required") {
		t.Fatalf("missing flag reached store: %v", e)
	}
}
