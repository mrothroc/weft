package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

const recoverFinishID = "22222222-2222-4222-8222-222222222222"
const recoverBeginID = "644ce676-cda0-5dca-881e-234da7d3017d"

type recoveryCLIFixture struct {
	t                       *testing.T
	record                  public.ProcessRecoveryRecord
	calls                   []string
	savedFinish, savedBegin *public.WorkerProcessRecoveryApplyResult
	replayBegin             bool
	live                    bool
	finishErr               error
	last                    public.WorkerProcessRecoveryApplyParams
}

func recoveryMarshal(t *testing.T, value any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func sealRecoveryFixture(t *testing.T, r *public.ProcessRecoveryRecord) {
	t.Helper()
	body := struct {
		Version  int                          `json:"version"`
		Host     public.ProcessHostIdentity   `json:"host"`
		Launches []public.ProcessLaunchRecord `json:"launches"`
	}{r.Version, r.Host, r.Launches}
	digest, err := public.DispatchRequestDigest(recoveryMarshal(t, body))
	if err != nil {
		t.Fatal(err)
	}
	r.Digest = digest
}

func newRecoveryCLIFixture(t *testing.T) *recoveryCLIFixture {
	t.Helper()
	leader := execproc.ProcessIdentity{PID: 41, Group: 41, Birth: "birth", Nonce: "launch"}
	e := execproc.ProcessEvidence{Nonce: "launch", Leader: leader, Owned: []execproc.ProcessIdentity{leader}, Joined: true}
	count := uint64(1)
	r := public.ProcessRecoveryRecord{Version: 1, Host: public.ProcessHostIdentity{ScopeID: strings.Repeat("a", 64), BootID: strings.Repeat("b", 64)}, Launches: []public.ProcessLaunchRecord{{Nonce: "launch", Phase: "finished", Evidence: &e, Uncertainty: "snapshot_unavailable", OutageCount: &count}}}
	sealRecoveryFixture(t, &r)
	return &recoveryCLIFixture{t: t, record: r}
}

func (f *recoveryCLIFixture) receipt(p public.WorkerProcessRecoveryApplyParams) public.WorkerProcessRecoveryApplyResult {
	f.t.Helper()
	r := public.WorkerProcessRecoveryApplyResult{Action: p.Action, OperationID: p.OperationID, CensusID: recoverBeginID, HoldID: "hold", ExpectedHoldRevision: p.ExpectedHoldRevision, ResultingHoldRevision: p.ExpectedHoldRevision + 1, RecoveryDigest: p.RecoveryDigest, State: "held_unknown", RecordedAt: time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC), QueueEffect: "still_held"}
	if p.Action == "finish_census" {
		r.Observation, r.Drain = p.Observation, p.Drain
		digest, err := public.DispatchRequestDigest(recoveryMarshal(f.t, p.Drain))
		if err != nil {
			f.t.Fatal(err)
		}
		r.ProofDigest = digest
		if p.Drain.State == "proven_drained" {
			r.State, r.QueueEffect = "proven_drained", "requeued"
		}
	}
	if _, err := public.DecodeWorkerProcessRecoveryApplyResult(recoveryMarshal(f.t, r)); err != nil {
		f.t.Fatal("invalid receipt fixture", err)
	}
	return r
}

func (f *recoveryCLIFixture) ports() workerRecoverHoldPorts {
	return workerRecoverHoldPorts{
		Binding: plugin.ComponentBinding{Owner: "provider", Capabilities: []plugin.CapabilityDecl{{Name: public.CapabilityProcessDrainRecovery}}},
		Identity: func(context.Context) (public.ProcessHostIdentity, error) {
			f.calls = append(f.calls, "identity")
			return f.record.Host, nil
		},
		List: func(_ context.Context, p host.WorkerListParams) (host.WorkerListResult, error) {
			f.calls = append(f.calls, "list")
			if !p.IncludeProcessDrains || !p.IncludeProcessRecovery {
				f.t.Fatal("incomplete list opt-in")
			}
			now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
			drain := &public.ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{*f.record.Launches[0].Evidence}}
			status := public.WorkerProcessDrainStatus{Provider: "provider", TaskID: "task", LeaseID: strings.Repeat("c", 64), HoldID: "hold", HoldRevision: 1, State: "held_unknown", ExecutionCorrelation: "unavailable", ObservedAt: now, HeldAt: &now, Drain: drain, Recovery: &f.record}
			return host.WorkerListResult{ObservedAt: &now, Workers: []host.WorkerListItem{{WorkerID: "worker", ProcessDrainMode: "hold_v1", ProcessDrains: []public.WorkerProcessDrainStatus{status}}}}, nil
		},
		Apply: func(_ context.Context, p public.WorkerProcessRecoveryApplyParams) (public.WorkerProcessRecoveryApplyResult, error) {
			if _, err := public.DecodeWorkerProcessRecoveryApplyParams(recoveryMarshal(f.t, p)); err != nil {
				f.t.Fatal("invalid request from CLI", err)
			}
			if p.Host != f.record.Host || p.HoldID != "hold" {
				f.t.Fatal("request lost origin or hold")
			}
			switch p.Action {
			case "read_receipt":
				var saved *public.WorkerProcessRecoveryApplyResult
				if p.OperationID == recoverFinishID {
					f.calls = append(f.calls, "read_finish")
					saved = f.savedFinish
					if p.ExpectedHoldRevision != 2 {
						f.t.Fatal("finish receipt revision")
					}
				} else {
					f.calls = append(f.calls, "read_begin")
					saved = f.savedBegin
					if p.OperationID != recoverBeginID || p.ExpectedHoldRevision != 1 {
						f.t.Fatal("begin receipt identity")
					}
				}
				if saved != nil {
					out := *saved
					out.Replayed = true
					return out, nil
				}
				return public.WorkerProcessRecoveryApplyResult{}, public.ErrorWithKind("NOT_FOUND", "absent", public.ErrorKindProcessRecoveryReceiptNotFound)
			case "begin_census":
				f.calls = append(f.calls, "begin")
				if p.OperationID != recoverBeginID || p.ExpectedHoldRevision != 1 || p.RecoveryDigest != f.record.Digest {
					f.t.Fatal("begin derivation or fence mismatch")
				}
				r := f.receipt(p)
				r.Replayed = f.replayBegin
				return r, nil
			case "finish_census":
				f.calls = append(f.calls, "finish")
				f.last = p
				if p.OperationID != recoverFinishID || p.CensusID != recoverBeginID || p.ExpectedHoldRevision != 2 || p.RecoveryDigest != f.record.Digest {
					f.t.Fatal("finish lost admitted census fence")
				}
				if f.finishErr != nil {
					return public.WorkerProcessRecoveryApplyResult{}, f.finishErr
				}
				return f.receipt(p), nil
			default:
				f.t.Fatal("unexpected recovery action")
			}
			return public.WorkerProcessRecoveryApplyResult{}, errors.New("unreachable")
		},
		Census: func(_ context.Context, r public.ProcessRecoveryRecord) ([]execproc.ProcessIdentity, error) {
			f.calls = append(f.calls, "census")
			if r.Digest != f.record.Digest || len(r.Launches) != 1 {
				f.t.Fatal("census lost full durable roster")
			}
			if f.live {
				return []execproc.ProcessIdentity{f.record.Launches[0].Evidence.Leader}, nil
			}
			return []execproc.ProcessIdentity{}, nil
		},
	}
}

func runRecoveryFixture(t *testing.T, ports workerRecoverHoldPorts, revision string) (string, string, error) {
	t.Helper()
	cmd := newWorkerRecoverHoldCommand(ports)
	var out, diagnostic bytes.Buffer
	cmd.SetContext(t.Context())
	cmd.SetOut(&out)
	cmd.SetErr(&diagnostic)
	if err := cmd.Flags().Parse([]string{"--expected-revision", revision, "--request-id", recoverFinishID, "--json"}); err != nil {
		t.Fatal(err)
	}
	err := cmd.RunE(cmd, []string{"hold"})
	return out.String(), diagnostic.String(), err
}

func recoveryExit(err error) int {
	if err == nil {
		return 0
	}
	if coded, ok := err.(interface{ ExitCode() int }); ok {
		return coded.ExitCode()
	}
	return -1
}

func TestWorkerRecoverHoldCLIFlow(t *testing.T) {
	f := newRecoveryCLIFixture(t)
	out, diagnostic, err := runRecoveryFixture(t, f.ports(), "1")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"identity", "read_finish", "read_begin", "list", "begin", "census", "finish"}
	if !reflect.DeepEqual(f.calls, want) {
		t.Fatalf("recovery order: %v", f.calls)
	}
	got, err := public.DecodeWorkerProcessRecoveryApplyResult([]byte(out))
	if err != nil || got.State != "proven_drained" || got.OperationID != recoverFinishID || got.CensusID != recoverBeginID || got.ExpectedHoldRevision != 2 || got.ResultingHoldRevision != 3 || got.Replayed {
		t.Fatal("bad positive receipt output", out, err)
	}
	if !strings.Contains(diagnostic, recoverFinishID) {
		t.Fatal("finish operation was not announced")
	}
}

func TestWorkerRecoverHoldCLIReceiptRetry(t *testing.T) {
	f := newRecoveryCLIFixture(t)
	r := f.record
	r.Launches = append([]public.ProcessLaunchRecord(nil), r.Launches...)
	e := *r.Launches[0].Evidence
	e.DrainKnown = true
	r.Launches[0].Evidence = &e
	sealRecoveryFixture(t, &r)
	p := public.WorkerProcessRecoveryApplyParams{Action: "finish_census", OperationID: recoverFinishID, ExpectedHoldRevision: 2, RecoveryDigest: f.record.Digest, Observation: &r, Drain: &public.ProcessDrain{State: "proven_drained", Evidence: []execproc.ProcessEvidence{e}}}
	saved := f.receipt(p)
	f.savedFinish = &saved
	out, _, err := runRecoveryFixture(t, f.ports(), "1")
	if err != nil {
		t.Fatal(err)
	}
	got, err := public.DecodeWorkerProcessRecoveryApplyResult([]byte(out))
	if err != nil || !got.Replayed || !reflect.DeepEqual(got.Observation, saved.Observation) || !reflect.DeepEqual(got.Drain, saved.Drain) {
		t.Fatal("retry replaced original accepted proof", out, err)
	}
	if !reflect.DeepEqual(f.calls, []string{"identity", "read_finish"}) {
		t.Fatal("retry sampled or mutated", f.calls)
	}
}

func TestWorkerRecoverHoldCLIPendingCannotResample(t *testing.T) {
	for _, saved := range []bool{true, false} {
		f := newRecoveryCLIFixture(t)
		if saved {
			r := f.receipt(public.WorkerProcessRecoveryApplyParams{Action: "begin_census", OperationID: recoverBeginID, ExpectedHoldRevision: 1, RecoveryDigest: f.record.Digest})
			f.savedBegin = &r
		} else {
			f.replayBegin = true
		}
		_, _, err := runRecoveryFixture(t, f.ports(), "1")
		if recoveryExit(err) != 1 {
			t.Fatal("pending census did not refuse with held exit", err)
		}
		want := []string{"identity", "read_finish", "read_begin"}
		if !saved {
			want = append(want, "list", "begin")
		}
		if !reflect.DeepEqual(f.calls, want) {
			t.Fatal("pending admission was not checked", f.calls)
		}
		for _, call := range f.calls {
			if call == "census" || call == "finish" || saved && call == "begin" {
				t.Fatal("pending/replayed begin admitted resampling", f.calls)
			}
		}
	}
}

func TestWorkerRecoverHoldCLIExitAndJSON(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		exit       int
		err        error
	}{
		{"conflict", "process_hold_conflict", 4, public.ErrorWithKind("CONFLICT", "private-canary", public.ErrorKindProcessHoldConflict)},
		{"origin", "process_recovery_origin_mismatch", 5, public.ErrorWithKind("UNAUTHORIZED", "private-canary", public.ErrorKindProcessRecoveryOriginMismatch)},
		{"unsupported", "process_recovery_unsupported", 3, public.ErrorWithKind("NOT_FOUND", "private-canary", public.ErrorKindMethodNotFound)},
		{"rollback", "process_recovery_failed", 1, public.ErrorWithKind("INTERNAL", "private-canary", public.ErrorKindProcessRecoveryApplyFailed)},
		{"unknown", "process_recovery_outcome_unknown", 6, errors.New("private-canary")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRecoveryCLIFixture(t)
			f.finishErr = tc.err
			out, diagnostic, err := runRecoveryFixture(t, f.ports(), "1")
			if recoveryExit(err) != tc.exit {
				t.Fatalf("exit=%d want=%d err=%v", recoveryExit(err), tc.exit, err)
			}
			var body struct {
				Error struct {
					Code      string `json:"code"`
					Operation string `json:"operation_id"`
				}
			}
			if json.Unmarshal([]byte(out), &body) != nil || body.Error.Code != tc.code || body.Error.Operation != recoverFinishID {
				t.Fatal("bad structured error", out)
			}
			if strings.Contains(out+diagnostic, "private-canary") {
				t.Fatal("raw provider error leaked")
			}
		})
	}
	f := newRecoveryCLIFixture(t)
	f.live = true
	out, _, err := runRecoveryFixture(t, f.ports(), "1")
	var result public.WorkerProcessRecoveryApplyResult
	if recoveryExit(err) != 1 || json.Unmarshal([]byte(out), &result) != nil || result.State != "held_unknown" || result.Action != "finish_census" {
		t.Fatal("unknown finish did not print actual receipt and exit held", out, err)
	}
}

func TestWorkerRecoverHoldCLIAdmissionRefusals(t *testing.T) {
	f := newRecoveryCLIFixture(t)
	ports := f.ports()
	ports.Binding.Capabilities = nil
	_, _, err := runRecoveryFixture(t, ports, "1")
	if recoveryExit(err) != 3 || len(f.calls) != 0 {
		t.Fatal("undeclared provider reached effects", f.calls, err)
	}
	f = newRecoveryCLIFixture(t)
	_, _, err = runRecoveryFixture(t, f.ports(), "01")
	if recoveryExit(err) != 2 || len(f.calls) != 0 {
		t.Fatal("noncanonical revision reached ports", f.calls, err)
	}
	cmd := newWorkerRecoverHoldCommand(f.ports())
	for _, key := range []string{"actor", "reason", "force", "all", "age"} {
		if cmd.Flags().Lookup(key) != nil {
			t.Fatal("unexpected recovery authority flag", key)
		}
	}
}

func TestWorkerRecoverHoldCLIHistoryRefusals(t *testing.T) {
	for _, which := range []string{"historical", "sticky", "wrong_boot"} {
		t.Run(which, func(t *testing.T) {
			f := newRecoveryCLIFixture(t)
			ports := f.ports()
			list := ports.List
			ports.List = func(ctx context.Context, p host.WorkerListParams) (host.WorkerListResult, error) {
				result, err := list(ctx, p)
				status := &result.Workers[0].ProcessDrains[0]
				var r public.ProcessRecoveryRecord
				if err := json.Unmarshal(recoveryMarshal(t, f.record), &r); err != nil {
					t.Fatal(err)
				}
				switch which {
				case "historical":
					status.Recovery = nil
				case "sticky":
					r.Launches[0].Uncertainty = "sticky"
					sealRecoveryFixture(t, &r)
					status.Recovery = &r
				case "wrong_boot":
					r.Host.BootID = strings.Repeat("d", 64)
					sealRecoveryFixture(t, &r)
					status.Recovery = &r
				}
				return result, err
			}
			_, _, err := runRecoveryFixture(t, ports, "1")
			want := 1
			if which == "wrong_boot" {
				want = 5
			}
			if recoveryExit(err) != want || !reflect.DeepEqual(f.calls, []string{"identity", "read_finish", "read_begin", "list"}) {
				t.Fatal("ineligible history reached census admission", f.calls, err)
			}
		})
	}
}

func TestWorkerRecoverHoldCommandRegistered(t *testing.T) {
	for _, cmd := range workerCmd.Commands() {
		if cmd.Name() == "recover-hold" {
			return
		}
	}
	t.Fatal("worker recover-hold command is not registered")
}

func TestWorkerRecoverHoldCensusWaitsForDurableBegin(t *testing.T) {
	f := newRecoveryCLIFixture(t)
	ports := f.ports()
	apply := ports.Apply
	observations := 0
	ports.Apply = func(ctx context.Context, p public.WorkerProcessRecoveryApplyParams) (public.WorkerProcessRecoveryApplyResult, error) {
		if p.Action == "begin_census" {
			return public.WorkerProcessRecoveryApplyResult{}, public.ErrorWithKind("INTERNAL", "rolled back", public.ErrorKindProcessRecoveryApplyFailed)
		}
		return apply(ctx, p)
	}
	ports.Census = func(context.Context, public.ProcessRecoveryRecord) ([]execproc.ProcessIdentity, error) {
		observations++
		return []execproc.ProcessIdentity{}, nil
	}
	_, _, err := runRecoveryFixture(t, ports, "1")
	if recoveryExit(err) != 1 || observations != 0 {
		t.Fatal("census observed before durable begin acknowledgement", err, observations)
	}
}

func TestWorkerRecoverHoldCLIOriginDerivation(t *testing.T) {
	for _, name := range []string{"listed_hold", "saved_receipt", "capture_failed"} {
		t.Run(name, func(t *testing.T) {
			f := newRecoveryCLIFixture(t)
			ports := f.ports()
			current := f.record.Host
			current.DerivationVersion = public.ProcessHostDerivationDarwinBootSessionUUID
			want := public.ErrorKindProcessRecoveryOriginUnverifiable
			ports.Identity = func(context.Context) (public.ProcessHostIdentity, error) {
				if name == "capture_failed" {
					return public.ProcessHostIdentity{}, context.DeadlineExceeded
				}
				return current, nil
			}
			if name == "capture_failed" {
				want = public.ErrorKindProcessRecoveryOriginCaptureFailed
			}

			var actions []string
			ports.Apply = func(_ context.Context, p public.WorkerProcessRecoveryApplyParams) (public.WorkerProcessRecoveryApplyResult, error) {
				actions = append(actions, p.Action)
				if p.Action != "read_receipt" {
					t.Fatalf("incompatible origin reached mutation: %s", p.Action)
				}
				if name == "saved_receipt" && p.OperationID == recoverFinishID {
					saved := f.receipt(public.WorkerProcessRecoveryApplyParams{
						Action: "finish_census", OperationID: recoverFinishID, ExpectedHoldRevision: 2,
						RecoveryDigest: f.record.Digest, Observation: &f.record,
						Drain: &public.ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{*f.record.Launches[0].Evidence}},
					})
					saved.Replayed = true
					return saved, nil
				}
				return public.WorkerProcessRecoveryApplyResult{}, public.ErrorWithKind("NOT_FOUND", "absent", public.ErrorKindProcessRecoveryReceiptNotFound)
			}
			ports.Census = func(context.Context, public.ProcessRecoveryRecord) ([]execproc.ProcessIdentity, error) {
				t.Fatal("incompatible origin reached census")
				return nil, nil
			}
			out, diagnostic, err := runRecoveryFixture(t, ports, "1")
			if recoveryExit(err) != 5 || !strings.Contains(out, `"code":"`+want+`"`) || diagnostic != "" {
				t.Fatalf("origin refusal code=%s exit=%d writes=%v output=%s diagnostic=%s", want, recoveryExit(err), actions, out, diagnostic)
			}
		})
	}
}
