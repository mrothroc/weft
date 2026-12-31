package cli

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

func TestDispatchRecoverySettleRefused(t *testing.T) {
	t.Setenv("WEFT_DB", "")
	root := t.TempDir()
	ctx := t.Context()
	encode := func(v any) json.RawMessage {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	journal := admissionstore.New(filepath.Join(root, ".weft", "daemon.db"))
	c := admissionstore.Candidate{Scope: string(encode([]string{"fake-daemon", "local", root})), Kind: "enqueue", Key: "key", Digest: strings.Repeat("a", 64), SessionRef: "session", FrozenRequest: encode(map[string]string{})}
	reserve := daemonproto.WorkSessionReserveParams{Version: 1, PreparationID: "prep", ExpectedProviderNamespace: "ledger", Begin: daemonproto.DispatchSessionBegin{TaskID: "task", RepoRoot: root, AgentID: "daemon:mcp", ExecutionSource: "enqueue", Metadata: map[string]string{}}}
	if err := journal.PrepareSession(ctx, c.Scope, c.Kind, c.Key, c.Digest, encode(reserve), time.Now()); err != nil {
		t.Fatal(err)
	}
	grant := daemonproto.WorkSessionReserveResult{Version: 1, PreparationID: "prep", ProviderNamespace: "ledger", SessionID: c.SessionRef, OwnershipToken: "private-owner", State: "reserved"}
	if err := journal.RecordReservation(ctx, "prep", encode(grant), time.Now()); err != nil {
		t.Fatal(err)
	}
	r, _, err := journal.PublishPreparation(ctx, c, "prep", "", func() string { return "run" })
	if err != nil {
		t.Fatal(err)
	}
	open, err := journal.BeginProviderEpoch(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	epoch, err := journal.RecordProviderHandle(ctx, r, open, encode(daemonproto.DispatchLifecycleOpenResult{Version: 1, Binding: open.Binding, ProviderNamespace: "ledger", Handle: daemonproto.DispatchLifecycleHandle{Generation: open.Generation, ClaimID: open.ClaimID, Token: "private-handle"}}))
	if err != nil {
		t.Fatal(err)
	}
	a, env, err := journal.BeginGuardedSubmission(ctx, r, epoch, admissionstore.DedupContract, "ledger", time.Now(), func(run executor.RunAdmission) ([]byte, error) {
		return json.Marshal(map[string]any{"admission_key": r.ProviderAdmissionKey, "run_admission": run, "task_id": "task", "task_spec": []byte("{}"), "required_engine": "engine", "labels": map[string]string{"project_root": root}, "contract": map[string]string{"execution_timeout": "30m"}})
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = journal.FinishGuardedSubmission(ctx, r, epoch, a.Token, "unknown"); err != nil {
		t.Fatal(err)
	}
	proof := daemonproto.DispatchRefusalReadResult{Identity: daemonproto.DispatchRefusalReadParams{Version: 1, Placement: "pool", Namespace: "ledger", ProviderAdmissionKey: r.ProviderAdmissionKey, RunID: "run", RequestDigest: env.RequestDigest, Binding: &open.Binding, AcceptanceEffectID: env.AcceptanceEffectID}, Decision: "refused", DecisionDigest: strings.Repeat("b", 64), FinalForOccurrence: true, Session: "inactive", Lease: "inactive"}
	transport := withFakeDaemonRouter(t, map[string]json.RawMessage{daemonproto.MethodDispatchRefusalRead: encode(proof)})
	invoke := func(verb string, flags ...string) (admissionstore.RecoveryView, error) {
		cmd := newDispatchRecoveryCommand()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(append([]string{verb, "--root", root, "--actor", "someone", "--admission-key", "key", "--run-id", "run"}, flags...))
		err := cmd.ExecuteContext(ctx)
		if strings.Contains(out.String(), "private-") {
			t.Fatal("private control leaked")
		}
		var view admissionstore.RecoveryView
		if err == nil {
			err = json.Unmarshal(out.Bytes(), &view)
		}
		return view, err
	}
	if v, e := invoke("inspect"); e != nil || !strings.Contains(v.RefusalHint, "settle-refused") {
		t.Fatal(e, v.RefusalHint)
	}
	for _, flags := range [][]string{nil, {"--reason", " "}, {"--reason", "incident", "--evidence-file", "fake"}, {"--reason", "incident", "--scope", "wrong"}} {
		if _, e := invoke("settle-refused", flags...); e == nil {
			t.Fatal("accepted", flags)
		}
	}
	done, err := invoke("settle-refused", "--reason", "incident", "--scope", r.Scope)
	if err != nil || !done.Submission.Sealed || done.Submission.Outcome != "rejected" || len(done.Audit) != 2 {
		t.Fatal(err, done.Submission.Outcome)
	}
	params := assertSingleDaemonRequest(t, transport, daemonproto.MethodDispatchRefusalRead)
	if _, err = daemonproto.DecodeDispatchRefusalReadParams(params); err != nil {
		t.Fatal(err)
	}
}
