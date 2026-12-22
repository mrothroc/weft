package dispatch

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

type optionsQueue struct {
	*guardedModeQueue
	f        *guardedModeFixture
	t        *testing.T
	declared bool
	reply    string
	failure  error
	wait     bool
	calls    int
	params   []byte
	sends    []hostproto.EnqueueParams
	lose     bool
	probeErr error
	refusal  error
}

func optionsFixture(t *testing.T) *optionsQueue {
	f := newGuardedModeFixture(t, 2, []string{"poll", "push"})
	f.path = f.service.deps.ProjectRoot + "/.weft/daemon.db"
	f.service.deps.AdmissionJournal = admissionstore.New(f.path)
	if err := f.service.journal().Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	q := &optionsQueue{guardedModeQueue: f.queue, t: t, f: f, declared: true, reply: `{"version":1,"provider_options":{"extra":"A"}}`}
	f.service.deps.Enqueuer = q
	return q
}

func (q *optionsQueue) db() *sql.DB {
	db, err := sql.Open("sqlite", "file:"+q.f.path+"?mode=ro")
	if err != nil {
		q.t.Fatal(err)
	}
	q.t.Cleanup(func() { _ = db.Close() })
	return db
}

func (q *optionsQueue) empty() {
	db := q.db()
	for _, table := range []string{"dispatch_admissions", "dispatch_preparations", "dispatch_enqueue_submissions", "dispatch_enqueue_attempts", "dispatch_provider_handles", "dispatch_provider_evidence"} {
		var n int
		if err := db.QueryRowContext(q.t.Context(), "SELECT count(*) FROM "+table).Scan(&n); err != nil || n != 0 {
			q.t.Fatalf("%s=%d err=%v", table, n, err)
		}
	}
	if q.f.mints != 0 || q.f.creator.count != 0 || len(q.reserveIDs) > 0 {
		q.t.Fatal("premature effects", q.effects)
	}
}

func (q *optionsQueue) DeclaresPoolOptions() bool { return q.declared }

func (q *optionsQueue) ResolvePoolOptions(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	q.calls++
	q.effects = append(q.effects, "resolve")
	q.params = slices.Clone(raw)
	q.empty()
	if _, ok := ctx.Deadline(); !ok {
		q.t.Fatal("no preparation deadline")
	}
	if q.wait {
		<-ctx.Done()
	}
	return json.RawMessage(q.reply), q.failure
}

func (q *optionsQueue) ValidateRunContract(context.Context) error {
	q.effects = append(q.effects, "run_contract")
	return q.probeErr
}

func (q *optionsQueue) CheckPoolAdmission(context.Context, daemonproto.PoolAdmissionCheckParams) (string, error) {
	q.effects = append(q.effects, "admission")
	return "", nil
}

func (q *optionsQueue) SubmitGuarded(ctx context.Context, p hostproto.EnqueueParams) (hostproto.EnqueueResult, error) {
	q.sends = append(q.sends, p)
	if q.lose {
		q.lose = false
		return hostproto.EnqueueResult{}, io.EOF
	}
	if q.refusal != nil {
		return hostproto.EnqueueResult{}, GuardedSubmissionFailure(q.refusal, p)
	}
	return q.guardedModeQueue.SubmitGuarded(ctx, p)
}

func (q *optionsQueue) prepare(in EnqueueInput) *PreparedEnqueue {
	p, err := q.f.service.PrepareEnqueue(q.t.Context(), in, ConfigSnapshot{})
	if err != nil {
		q.t.Fatal(err, q.effects)
	}
	return p
}

func (q *optionsQueue) submit(p *PreparedEnqueue) {
	if _, err := p.Submit(q.t.Context()); err != nil {
		q.t.Fatal(err)
	}
}

func TestPoolOptionsLegacyEnqueueGolden(t *testing.T) {
	for _, target := range []string{"", "remote"} {
		for _, opts := range []map[string]string{nil, {}, {"key": "value"}} {
			q := optionsFixture(t)
			q.declared = false
			in := guardedModeInput(target).EnqueueInput
			in.ProviderOptions = opts
			q.submit(q.prepare(in))
			raw, _ := json.Marshal(q.sends[0])
			mode := "poll"
			trace := []string{"run_contract", "admission", "reserve", "submit"}
			if target != "" {
				mode = "push"
				trace = []string{"run_contract", "admission", "reserve", "upload", "submit"}
			}
			if q.calls != 0 || !slices.Equal(q.effects, trace) {
				t.Fatal(q.effects)
			}
			golden, err := os.ReadFile("testdata/pool-options-" + mode + ".golden")
			if err != nil {
				t.Fatal(err)
			}
			p := q.sends[0]
			b := p.LifecycleBinding
			spec := strings.ReplaceAll(`{"task":{"id":"task","title":"payload","description":"payload","status":"","priority":""},"process":{"current_state":"","available_transitions":null,"gate_requirements":null},"context":{"knowledge":null,"extra":{"work_session_id":"@session@"}},"verification":null}`,
				"@session@", b.SessionID)
			options := ""
			if len(opts) > 0 {
				options = `,"provider_options":{"key":"value"}`
			}
			want := strings.NewReplacer(
				"@authority_id@", b.AuthorityID,
				"@provider_admission_key@", b.ProviderAdmissionKey,
				"@input_digest@", b.InputDigest,
				"@session_id@", b.SessionID,
				"@preparation_id@", b.PreparationID,
				"@repo_root@", q.f.service.deps.ProjectRoot,
				"@claim_id@", p.LifecycleHandle.ClaimID,
				"@token@", p.LifecycleHandle.Token,
				"@acceptance_effect_id@", p.AcceptanceEffectID,
				"@session_ownership_token@", p.SessionOwnershipToken,
				"@dispatched_at@", q.requests[0].Run.DispatchedAt.Format(time.RFC3339Nano),
				"@task_spec@", base64.StdEncoding.EncodeToString([]byte(spec)),
				"@expected_dedup_namespace_id@", q.receiptProvider().Namespace,
				"@options@", options,
			).Replace(strings.TrimSpace(string(golden)))
			_, body, _ := strings.Cut(want, `"request":`)
			body, _, _ = strings.Cut(body, `,"available_executors":`)
			digest, err := daemonproto.DispatchRequestDigest([]byte(body))
			if err != nil {
				t.Fatal(err)
			}
			want = strings.ReplaceAll(want,
				"@request_digest@", digest)
			if !bytes.Equal(raw, []byte(want)) {
				t.Fatalf("legacy %s changed: %s", mode, raw)
			}
		}
	}
}

func TestPoolOptionsFirstProviderCall(t *testing.T) {
	for _, target := range []string{"", "remote", "cloud"} {
		for _, prompt := range []bool{false, true} {
			q := optionsFixture(t)
			in := guardedModeInput(target)
			mode := "poll"
			if target != "" {
				mode = "push"
			}
			if prompt {
				in.TaskID = ""
				in.AdmissionKey = ""
				p, err := q.f.service.PrepareDispatch(t.Context(), in, ConfigSnapshot{})
				if err != nil {
					t.Fatal(err)
				}
				if _, err = p.Submit(t.Context()); err != nil {
					t.Fatal(err)
				}
			} else {
				q.submit(q.prepare(in.EnqueueInput))
			}
			if q.calls != 1 || q.effects[0] != "resolve" || !slices.Contains(q.effects, "admission") || len(q.reserveIDs) != 1 || len(q.sends) != 1 || string(q.params) != `{"version":1,"mode":"`+mode+`","provider_options":{}}` {
				t.Errorf("trace=%v params=%s", q.effects, q.params)
			}
		}
	}
}

func (q *optionsQueue) refused(rejected bool) {
	in := guardedModeInput("").EnqueueInput
	in.TaskID = ""
	p, err := q.f.service.PrepareEnqueue(q.t.Context(), in, ConfigSnapshot{})
	if p != nil || err == nil || strings.Contains(err.Error(), "canary") || q.calls != 1 || !slices.Equal(q.effects, []string{"resolve"}) || (ClassifySubmission(err) == SubmissionRejected) != rejected || (DiagnoseAdmissionPolicy(err) != nil) != rejected {
		q.t.Errorf("error=%v calls=%v", err, q.effects)
	}
	if q.wait && !errors.Is(err, context.DeadlineExceeded) {
		q.t.Errorf("lost deadline: %v", err)
	}
	q.empty()
}

func TestPoolOptionsRefusalBeforeReservation(t *testing.T) {
	q := optionsFixture(t)
	pe, _ := daemonproto.EncodeResolvePoolOptionsRefusal("missing")
	validated := validatedGuardedError(t, pe)
	validated.Message = pe.Message
	q.failure = validated
	q.refused(true)
}

func TestPoolOptionsFailureBeforeEffects(t *testing.T) {
	bare, _ := daemonproto.EncodeResolvePoolOptionsRefusal("missing")
	for name, err := range map[string]error{"transport": errors.New("canary"), "crash": io.EOF, "unsupported": errors.New("METHOD_NOT_SUPPORTED"), "bare": bare, "timeout": context.DeadlineExceeded, "late": nil} {
		t.Run(name, func(t *testing.T) {
			q := optionsFixture(t)
			q.failure = err
			q.wait = name == "timeout" || name == "late"
			if q.wait {
				q.f.service.deps.PreparationTimeout = 100 * time.Millisecond
			}
			q.refused(false)
		})
	}
	for _, raw := range []string{"", "{", "null", `{"version":1}`, `{"version":2,"provider_options":{}}`, `{"version":1,"provider_options":{},"x":0}`, `{"version":1,"provider_options":{}}{}`} {
		q := optionsFixture(t)
		q.reply = raw
		q.refused(false)
	}
}

func TestPoolOptionsCompleteMap(t *testing.T) {
	q := optionsFixture(t)
	in := guardedModeInput("").EnqueueInput
	in.ProviderOptions = map[string]string{"K": "", "value": " α "}
	q.reply = `{"version":1,"provider_options":{"K":"","value":" α ","extra":"A"}}`
	p := q.prepare(in)
	in.ProviderOptions["K"] = "changed"
	q.submit(p)
	want := map[string]string{"K": "", "value": " α ", "extra": "A"}
	if !maps.Equal(q.requests[0].Contract.ProviderOptions, want) {
		t.Errorf("sent %v", q.requests[0].Contract.ProviderOptions)
	}
	for _, obj := range []string{`{}`, `{"K":"other"}`, `{"k":""}`, `{"K":"","K":""}`, `{"K":"","K":""}`, `{"K":"","\u004b":""}`, `{"K":null}`, `{"K":1}`, `{"K":"","x":"` + string([]byte{255}) + `"}`, `{"K":"","x":"` + strings.Repeat("a", 16385) + `"}`, `{"K":"","` + strings.Repeat("a", 129) + `":""}`} {
		q := optionsFixture(t)
		in.ProviderOptions = map[string]string{"K": ""}
		q.reply = `{"version":1,"provider_options":` + obj + `}`
		if p, err := q.f.service.PrepareEnqueue(t.Context(), in, ConfigSnapshot{}); p != nil || err == nil {
			t.Errorf("accepted %.60s", obj)
		}
		q.empty()
	}
}

func TestPoolOptionsFrozenReplay(t *testing.T) {
	q := optionsFixture(t)
	in := guardedModeInput("remote").EnqueueInput
	q.prepare(in)
	q.reply = `{"version":1,"provider_options":{"extra":"B"}}`
	q.f.service = NewService(q.f.service.deps)
	q.lose = true
	if _, err := q.prepare(in).Submit(t.Context()); err == nil {
		t.Fatal("lost send accepted")
	}
	q.submit(q.prepare(in))
	q.submit(q.prepare(in))
	identity, err := q.f.service.admissionIdentity("enqueue", pushQueue, in.AdmissionKey, in, ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	var digest string
	var frozen, request []byte
	if err := q.db().QueryRowContext(t.Context(), "SELECT dispatch_admissions.input_digest,frozen_request,request FROM dispatch_admissions JOIN dispatch_enqueue_submissions USING(run_id)").Scan(&digest, &frozen, &request); err != nil {
		t.Fatal(err)
	}
	if digest != identity.Digest || q.f.uploader.calls != 1 || q.calls != 1 || len(q.reserveIDs) != 1 || len(q.sends) != 2 || !bytes.Equal(q.sends[0].Request, request) || !bytes.Equal(q.sends[1].Request, request) || !bytes.Contains(frozen, []byte(`"extra":"A"`)) || !bytes.Contains(request, []byte(`"extra":"A"`)) {
		t.Fatalf("resolver=%d sends=%d effects=%v", q.calls, len(q.sends), q.effects)
	}
	in.ProviderOptions = map[string]string{"extra": "A"}
	if _, err := q.f.service.PrepareEnqueue(t.Context(), in, ConfigSnapshot{}); err == nil || q.calls != 1 {
		t.Fatal("changed intent replayed")
	}
}

func TestPoolOptionsBypass(t *testing.T) {
	q := optionsFixture(t)
	d := &q.f.service.deps
	d.Enqueuer = nil
	d.LocalEnqueuer = q
	d.Registry = reviewRegistry(t)
	in := guardedModeInput("").EnqueueInput
	in.Executor = "fixture"
	q.submit(q.prepare(in))
	if q.calls != 0 || len(q.sends) != 1 {
		t.Fatal(q.effects)
	}
}

func TestPoolOptionsLimits(t *testing.T) {
	key := func(i int) string { return fmt.Sprintf("%0128d", i) }
	options := make(map[string]string)
	for i := range 64 {
		options[key(i)] = ""
	}
	for i := range 3 {
		options[key(i)] = strings.Repeat("x", 16<<10)
	}
	raw, _ := json.Marshal(options)
	options[key(3)] = strings.Repeat("x", (64<<10)-len(raw))
	raw, _ = json.Marshal(options)
	q := optionsFixture(t)
	q.reply = `{"version":1,"provider_options":` + string(raw) + `}`
	q.submit(q.prepare(guardedModeInput("").EnqueueInput))
	if !maps.Equal(q.requests[0].Contract.ProviderOptions, options) {
		t.Fatal("lost at-limit defaults")
	}
	for _, obj := range []string{string(raw[:len(raw)-1]) + " }", strings.Replace(string(raw), "x", "<", 1), strings.Replace(string(raw), "x", "xx", 1)} {
		q := optionsFixture(t)
		q.reply = `{"version":1,"provider_options":` + obj + `}`
		q.refused(false)
	}
	options[key(3)] = ""
	options[key(64)] = ""
	raw, _ = json.Marshal(options)
	q = optionsFixture(t)
	q.reply = `{"version":1,"provider_options":` + string(raw) + `}`
	q.refused(false)
	for _, opts := range []map[string]string{options, {"K": "", "K": "alias"}, {"key": "\xff"}} {
		q := optionsFixture(t)
		in := guardedModeInput("").EnqueueInput
		in.ProviderOptions = opts
		if _, err := q.f.service.PrepareEnqueue(t.Context(), in, ConfigSnapshot{}); err == nil || len(q.effects) != 0 {
			t.Fatalf("invalid caller: %v %v", err, q.effects)
		}
		q.empty()
	}
}

func TestPoolOptionsUploadCollision(t *testing.T) {
	for _, key := range []string{"extra", "Extra", "sha256"} {
		q := optionsFixture(t)
		sessions := new(admissionSessions)
		q.sessions = sessions
		q.f.uploader.options = map[string]string{key: "collision"}
		if _, err := q.f.service.PrepareEnqueue(t.Context(), guardedModeInput("cloud").EnqueueInput, ConfigSnapshot{}); err == nil || len(q.reserveIDs) != 1 || len(q.sends) != 0 || len(sessions.abandoned) != 1 {
			t.Fatalf("%s: %v effects=%v released=%v", key, err, q.effects, sessions.abandoned)
		}
	}
}

func TestGuardedDispatchOptionsEvidence(t *testing.T) {
	for _, reason := range []any{nil, 42, "", strings.Repeat("a", 65), "a b", "bad\n", "é", "a.b", "extra"} {
		pe := daemonproto.ErrorWithKindAndReason("INVALID_PARAMS", "canary", "dispatch_options_invalid", "missing")
		switch reason {
		case nil:
			delete(pe.Details, "reason")
		case "extra":
			pe.Details["guidance"] = "canary"
		default:
			pe.Details["reason"] = reason
		}
		err := GuardedSubmissionFailure(validatedGuardedError(t, pe), hostproto.EnqueueParams{})
		if ClassifySubmission(err) != SubmissionRejected || DiagnoseAdmissionPolicy(err) != nil || strings.Contains(err.Error(), "canary") {
			t.Errorf("accepted invalid details %v: %v", reason, err)
		}
	}
	pe := daemonproto.ErrorWithKindAndReason("INVALID_PARAMS", "canary", "dispatch_options_invalid", "patch_policy_missing")
	if err := GuardedSubmissionFailure(pe, hostproto.EnqueueParams{}); ClassifySubmission(err) != SubmissionUnknown || DiagnoseAdmissionPolicy(err) != nil {
		t.Fatal("map supplied authority")
	}
	if DiagnoseAdmissionPolicy(SafeLifecycleDiagnostic(validatedGuardedError(t, pe))) != nil {
		t.Fatal("accepted legacy refusal outside enqueue")
	}
}

func TestPoolOptionsSpecializedPaths(t *testing.T) {
	for _, kind := range []string{"scheduler", "continuation"} {
		t.Run(kind, func(t *testing.T) {
			q := optionsFixture(t)
			q.probeErr = errors.New("historical contract probe")
			in := guardedModeInput("").EnqueueInput
			ctx := t.Context()
			if kind == "scheduler" {
				in.SchedulerOrigin = &daemonproto.SchedulerDispatchOrigin{}
				ctx = context.WithValue(ctx, schedulerSelectionKey{}, daemonproto.SchedulerDispatchSelection{})
			} else {
				ctx = context.WithValue(ctx, continuationKey{}, &continuation{})
			}
			if _, err := q.f.service.PrepareEnqueue(ctx, in, ConfigSnapshot{}); !errors.Is(err, q.probeErr) || q.calls != 0 {
				t.Fatalf("unexpected trace %v err=%v", q.effects, err)
			}
		})
	}
	s, rpc, _, in := namedPlacementFixture(t)
	q := optionsFixture(t)
	s.deps.Enqueuer = q
	p, err := s.PrepareDispatch(t.Context(), in, ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.FinalizeSession(t.Context())
	if _, err = p.Submit(t.Context()); err != nil || len(rpc.envelopes) != 1 || q.calls != 0 {
		t.Fatalf("named placement: %v calls=%v", err, q.effects)
	}
}

func TestPoolOptionsReplayAfterLostAcceptance(t *testing.T) {
	q := optionsFixture(t)
	in := guardedModeInput("").EnqueueInput
	q.receiptProvider().Hooks.After = func(_ context.Context, method string) error {
		if method == hostproto.MethodEnqueue {
			return io.EOF
		}
		return nil
	}
	first, err := q.prepare(in).Submit(t.Context())
	if err == nil || first.SubmissionOutcome != SubmissionUnknown {
		t.Fatalf("expected unknown, got %v %v", first.SubmissionOutcome, err)
	}
	q.f.service = NewService(q.f.service.deps)
	q.failure = errors.New("resolver offline")
	next, err := q.prepare(in).Submit(t.Context())
	if err != nil || next.SubmissionOutcome != SubmissionAccepted || first.RunID != next.RunID || first.SessionID != next.SessionID || q.calls != 1 || len(q.sends) != 1 || len(q.reserveIDs) != 1 {
		t.Fatalf("receipt replay: %v effects=%v", err, q.effects)
	}
}

func TestGuardedDispatchOptionsEarlierUnknown(t *testing.T) {
	q := optionsFixture(t)
	sessions := new(admissionSessions)
	q.sessions = sessions
	in := guardedModeInput("").EnqueueInput
	q.lose = true
	if _, err := q.prepare(in).Submit(t.Context()); err == nil {
		t.Fatal("lost send accepted")
	}
	q.refusal = validatedGuardedError(t, daemonproto.ErrorWithKindAndReason("INVALID_PARAMS", "canary", "dispatch_options_invalid", "patch_policy_missing"))
	out, err := q.prepare(in).Submit(t.Context())
	if err == nil || out.SubmissionOutcome != SubmissionUnknown || len(sessions.abandoned) != 0 || len(q.sends) != 2 {
		t.Fatalf("unknown overridden: %v %v %v", out.SubmissionOutcome, err, sessions.abandoned)
	}
}
