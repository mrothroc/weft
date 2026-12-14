package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
	hd "wefthq.dev/weft/sdlc-contract/humandecision"
)

type decisionArgs = map[string]any
type decisionView struct {
	ContractVersion int    `json:"contract_version"`
	ID              string `json:"request_id"`
	Project         string `json:"project_id"`
	Subject         string `json:"subject_kind"`
	RequestedBy     string `json:"requested_by"`
	Created         string `json:"created_at"`
	Updated         string `json:"updated_at"`
	State, Question string
	Options         []hd.Option
	Answer          *struct {
		ID                          string `json:"request_id"`
		Option, Note, Actor, Effect string
		Role                        string `json:"decided_by"`
		Time                        string `json:"decided_at"`
		Knowledge                   string `json:"knowledge_decision_id"`
	}
	Cancellation *struct {
		Actor, Note string
		Time        string `json:"cancelled_at"`
	}
}

type waitResult struct {
	Request  decisionView
	TimedOut bool `json:"timed_out"`
}

type decisionFixture struct {
	t             *testing.T
	p             *Plugin
	path, project string
	scenario      hd.Scenario
}

func openDecisionPlugin(t *testing.T, path string) *Plugin {
	t.Helper()
	store, err := storeinit.OpenSQLite(path, filepath.Dir(path), false)
	if err != nil {
		t.Fatal(err)
	}
	p, err := New("", WithStore(store))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	return p
}

func newDecisionFixture(t *testing.T, s hd.Scenario) *decisionFixture {
	t.Helper()
	if s.Question == "" {
		s = hd.Scenario{Question: "Choose", Note: "check totals", Options: []hd.Option{{Key: "first", Label: "Direct"}, {Key: "second", Label: "Stage"}}}
	}
	f := &decisionFixture{t: t, path: filepath.Join(t.TempDir(), "decisions.db"), scenario: s}
	f.p = openDecisionPlugin(t, f.path)
	f.project = f.newProject("imports")
	return f
}

func (f *decisionFixture) newProject(name string) string {
	var result struct{ ID string }
	f.call("projects", decisionArgs{"action": "create", "name": name}, &result)
	return result.ID
}

func (f *decisionFixture) call(tool string, a decisionArgs, dst any) {
	f.t.Helper()
	raw, err := f.p.HandleRequest(f.t.Context(), tool, mustMarshal(f.t, a))
	if err != nil {
		f.t.Fatalf("%s.%s: %v", tool, a["action"], err)
	}
	if err = json.Unmarshal(raw, dst); err != nil {
		f.t.Fatalf("decode %s: %v", raw, err)
	}
}

func (f *decisionFixture) request() decisionArgs {
	var opts []decisionArgs
	for _, o := range f.scenario.Options {
		opts = append(opts, decisionArgs{"key": o.Key, "label": o.Label})
	}
	return decisionArgs{"action": "request", "project_id": f.project, "question": f.scenario.Question, "options": opts}
}

func (f *decisionFixture) write(a decisionArgs) (v decisionView) {
	f.t.Helper()
	f.call("decisions", a, &v)
	return
}

func (f *decisionFixture) answer(id string) decisionArgs {
	return decisionArgs{"action": "answer", "request_id": id, "option": "second", "note": f.scenario.Note, "decided_by": "human"}
}

func (f *decisionFixture) await(id string, seconds int) (r waitResult) {
	f.call("decisions", decisionArgs{"action": "await", "request_id": id, "timeout_seconds": seconds}, &r)
	return
}

func (f *decisionFixture) code(a decisionArgs) string {
	_, err := f.p.HandleRequest(f.t.Context(), "decisions", mustMarshal(f.t, a))
	return decisionCode(err)
}

func decisionCode(err error) string {
	if err == nil {
		return "OK"
	}
	var pe *ProtocolError
	if !errors.As(err, &pe) {
		return err.Error()
	}
	if pe.Code == "CONFLICT" {
		kind, _ := pe.Details["error_kind"].(string)
		return pe.Code + "/" + kind
	}
	return pe.Code
}

func (f *decisionFixture) dbExec(query string) {
	f.t.Helper()
	if _, err := f.p.Store().(*sqlite.SQLiteStore).DB().Exec(query); err != nil {
		f.t.Fatal(err)
	}
}

// The waiter must finish its first read before the writer starts. Virtual
// time advances only when the entire bubble is durably blocked.
func (f *decisionFixture) concurrent(id string, cmd decisionArgs) (written decisionView, wait waitResult) {
	input := mustMarshal(f.t, decisionArgs{"action": "await", "request_id": id, "timeout_seconds": 10})
	synctest.Test(f.t, func(t *testing.T) {
		done := make(chan error, 1)
		go func() {
			raw, err := f.p.HandleRequest(t.Context(), "decisions", input)
			if err == nil {
				err = json.Unmarshal(raw, &wait)
			}
			done <- err
		}()
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("await exited before write: %v", err)
		default:
		}
		raw, err := f.p.HandleRequest(t.Context(), "decisions", mustMarshal(t, cmd))
		if err != nil {
			t.Fatal(err)
		}
		if err = json.Unmarshal(raw, &written); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		if err = <-done; err != nil {
			t.Fatal(err)
		}
		if wait.TimedOut || time.Since(start) >= 10*time.Second {
			t.Fatal("await did not wake before timeout")
		}
	})
	return
}

func TestDecisionsRequestAnswerAwaitRoundTrip(t *testing.T) {
	f := newDecisionFixture(t, hd.Scenario{})
	pending := f.write(f.request())
	var page struct{ Items []decisionView }
	f.call("decisions", decisionArgs{"action": "list", "view": "requests", "project_id": f.project}, &page)
	if pending.ID == "" || pending.Subject != "project" || !reflect.DeepEqual(page.Items, []decisionView{pending}) {
		t.Fatalf("pending request missing: %+v", page)
	}
	result, wait := f.concurrent(pending.ID, f.answer(pending.ID))
	if result.Answer == nil || result.Answer.ID != pending.ID || result.Answer.Option != "second" || result.Answer.Effect != "recorded" || !reflect.DeepEqual(wait.Request, result) {
		t.Fatalf("answer/await mismatch: %+v %+v", result, wait)
	}
}

func TestDecisionsAnswerIdempotentConflict(t *testing.T) {
	f := newDecisionFixture(t, hd.Scenario{})
	id := f.write(f.request()).ID
	cmd := f.answer(id)
	delete(cmd, "note")
	first := f.write(cmd)
	cmd["note"] = ""
	if got := f.write(cmd); !reflect.DeepEqual(got, first) {
		t.Fatalf("receipt changed: %+v", got)
	}
	cmd["note"] = "different"
	if got := f.code(cmd); got != "CONFLICT/decision_answer_conflict" {
		t.Fatalf("different note: %s", got)
	}
	cmd["note"] = ""
	cmd["option"] = "first"
	if got := f.code(cmd); got != "CONFLICT/decision_answer_conflict" {
		t.Fatalf("different key: %s", got)
	}
	if !reflect.DeepEqual(first, f.await(id, 0).Request) {
		t.Fatal("winner overwritten")
	}
}

func TestDecisionAnswerKnowledgeSearch(t *testing.T) {
	f := newDecisionFixture(t, hd.Scenario{})
	id := f.write(f.request()).ID
	v := f.write(f.answer(id))
	items := f.search(f.project, id)
	if len(items) != 1 || v.Answer == nil || items[0].ID != v.Answer.Knowledge || !strings.Contains(items[0].Title, "["+id+"] second") || items[0].Rationale != f.scenario.Note {
		t.Fatalf("missing linked answer: %+v", items)
	}
	var kb struct {
		Status string
		Role   string `json:"decided_by"`
	}
	f.call("knowledge", decisionArgs{"action": "get", "decision_id": items[0].ID}, &kb)
	if kb.Status != "approved" || kb.Role != "human" {
		t.Fatalf("KB row: %+v", kb)
	}
}

type decisionHit struct{ ID, Title, Rationale string }

func (f *decisionFixture) search(project, id string) []decisionHit {
	var r struct{ Items []decisionHit }
	f.call("knowledge", decisionArgs{"action": "search", "project_id": project, "query": id}, &r)
	return r.Items
}

func TestHumanDecisionKeyValidation(t *testing.T) {
	f := newDecisionFixture(t, hd.Scenario{})
	for _, k := range []string{"", "two words", "_key", "abc\n", strings.Repeat("x", 65)} {
		cmd := f.request()
		cmd["options"] = []decisionArgs{{"key": k, "label": "bad key"}}
		if got := f.code(cmd); got != "INVALID_PARAMS" {
			t.Errorf("key %q: %s", k, got)
		}
	}
}

func (f *decisionFixture) cancelWait(id string) string {
	ctx, cancel := context.WithCancel(f.t.Context())
	defer cancel()
	input := mustMarshal(f.t, decisionArgs{"action": "await", "request_id": id})
	var code string
	synctest.Test(f.t, func(t *testing.T) {
		ch := make(chan error, 1)
		go func() { _, err := f.p.HandleRequest(ctx, "decisions", input); ch <- err }()
		synctest.Wait()
		cancel()
		if err := <-ch; errors.Is(err, context.Canceled) {
			code = "cancelled"
		} else {
			code = decisionCode(err)
		}
	})
	return code
}

func TestHumanDecisionProjectScopeAndPagination(t *testing.T) {
	f := newDecisionFixture(t, hd.Scenario{})
	first := f.write(f.request())
	other := f.request()
	other["project_id"] = f.newProject("foreign")
	f.write(other)
	second := f.write(f.request())
	f.write(f.answer(first.ID))
	f.dbExec("UPDATE human_decision_requests SET created_at='2026-01-01T00:00:00.000000000Z'")
	ids := []string{first.ID, second.ID}
	if ids[0] > ids[1] {
		ids[0], ids[1] = ids[1], ids[0]
	}
	type page struct {
		Version    int `json:"contract_version"`
		Items      []decisionView
		Pagination struct {
			HasMore bool `json:"has_more"`
		}
	}
	q := decisionArgs{"action": "list", "view": "requests", "subject_kind": "project", "project_id": f.project, "state": "all", "limit": 1}
	for i, id := range ids {
		q["offset"] = i
		var got page
		f.call("decisions", q, &got)
		if got.Version != hd.Version || len(got.Items) != 1 || got.Items[0].ID != id || got.Pagination.HasMore != (i == 0) {
			t.Fatalf("wrong scoped page: %+v", got)
		}
	}
	if n := f.pending(); n != 1 {
		t.Fatalf("pending count %d", n)
	}
	var records struct{ Items []decisionHit }
	f.call("decisions", decisionArgs{"action": "list", "project_id": f.project}, &records)
	if len(records.Items) != 1 || records.Items[0].ID != f.await(first.ID, 0).Request.Answer.Knowledge {
		t.Fatalf("default view changed: %+v", records)
	}
}

func TestHumanDecisionRejectInvalidInputs(t *testing.T) {
	f := newDecisionFixture(t, hd.Scenario{})
	id := f.write(f.request()).ID
	for _, bad := range []decisionArgs{
		{"action": "list", "state": "all", "project_id": f.project},
		{"action": "list", "view": "requests", "status": "proposed", "project_id": f.project},
		{"action": "await", "timeout_seconds": 21, "request_id": id},
		{"action": "await", "timeout_seconds": nil, "request_id": id},
		{"action": "await", "timeout_seconds": -1, "request_id": id},
		{"action": "answer", "request_id": id, "decided_by": "agent", "option": "first"},
		{"action": "answer", "request_id": id, "decided_by": "human", "option": "first", "note": nil},
		{"action": "cancel", "request_id": id, "actor": "forged"},
		{"action": "request", "project_id": f.project, "question": "q", "options": []decisionArgs{{"key": "first", "label": "one", "effect": "redirected"}}},
	} {
		if got := f.code(bad); got != "INVALID_PARAMS" {
			t.Errorf("accepted invalid input %+v: %s", bad, got)
		}
	}
	if f.pending() != 1 {
		t.Fatal("invalid commands changed the request set")
	}
}

func TestHumanDecisionReceiptFailureRollsBackKB(t *testing.T) {
	f := newDecisionFixture(t, hd.Scenario{})
	r := f.write(f.request())
	f.dbExec("CREATE TEMP TRIGGER refuse_receipt BEFORE UPDATE ON human_decision_requests BEGIN SELECT RAISE(ABORT,'receipt refused'); END")
	if f.code(f.answer(r.ID)) == "OK" {
		t.Fatal("successful partial answer")
	}
	if n, k := f.counts(r.ID); n != 0 || k != 0 || !reflect.DeepEqual(f.await(r.ID, 0).Request, r) {
		t.Fatalf("failed transaction leaked %d receipts, %d KB records", n, k)
	}
}

type decisionBudgetKey struct{}
type decisionProbe struct {
	t        *testing.T
	prepared service.RunIntent
	first    storage.Store
	finals   []service.RunFinal
	reject   error
}

func (p *decisionProbe) Prepared(ctx context.Context, tx storage.Store, i service.RunIntent) error {
	b, err := tx.(storage.RunDecisionTx).RunBinding(ctx, i.RequestID)
	if err != nil || p.first != nil || i.Token == "" || !strings.Contains(b.Prepared, i.Token) || i.Fingerprint != b.Fingerprint || i.Generation != b.Parked || i.Actor != "operator" || ctx.Value(decisionBudgetKey{}) != "scoped" {
		p.t.Fatalf("preparation: %+v %+v %v", i, b, err)
	}
	p.first, p.prepared = tx, i
	return p.reject
}
func (p *decisionProbe) Finalized(ctx context.Context, tx storage.Store, f service.RunFinal) error {
	task, err := tx.GetTask(ctx, f.TaskID)
	if err != nil || tx == p.first || f.RunIntent != p.prepared || f.TaskStamp != timefmt.Format(task.UpdatedAt) || f.Claim != "operator" || task.ClaimedBy != f.Claim || f.AnswerReference != storage.DecisionFingerprint([]byte("yes\ncheck totals")) || ctx.Value(decisionBudgetKey{}) != "scoped" {
		p.t.Fatalf("final: %+v %+v %v", task, f, err)
	}
	binding, err := tx.(storage.RunDecisionTx).RunBinding(ctx, f.RequestID)
	if err != nil || binding == nil || binding.Receipt == nil || binding.Receipt.Answer == nil || binding.Receipt.Answer.Actor != f.Actor || binding.Resolved != "" {
		p.t.Fatalf("final writer must see staged receipt before daemon CAS: %+v %v", binding, err)
	}
	// The knowledge row is already visible on the borrowed transaction.
	hits, err := tx.SearchKnowledge(ctx, f.RequestID, storage.DecisionFilter{})
	if err != nil || len(hits.Items) != 1 {
		p.t.Fatalf("knowledge before CAS: %+v %v", hits, err)
	}
	p.finals = append(p.finals, f)
	return nil
}

type checkedDecisionStore struct {
	*sqlite.SQLiteStore
	t             *testing.T
	writes, reads int
	interrupt     context.CancelFunc
}

func (s *checkedDecisionStore) WithTx(ctx context.Context, fn func(storage.Store) error) error {
	if ctx.Value(decisionBudgetKey{}) != "scoped" {
		s.t.Fatal("writer missing caller budget")
	}
	s.writes++
	if s.writes == 2 && s.interrupt != nil {
		s.interrupt()
		return ctx.Err()
	}
	return s.SQLiteStore.WithTx(ctx, fn)
}
func (s *checkedDecisionStore) WithReadTx(ctx context.Context, fn func(storage.Store) error) error {
	if ctx.Value(decisionBudgetKey{}) != "scoped" {
		s.t.Fatal("snapshot missing caller budget")
	}
	s.reads++
	return s.SQLiteStore.WithReadTx(ctx, fn)
}

type checkedDecisionInbox struct {
	*escalation.LazyStore
	t *testing.T
}

func (s checkedDecisionInbox) ListAllEscalationsLimited(ctx context.Context, n int) ([]*escalation.Escalation, error) {
	if ctx.Value(decisionBudgetKey{}) != "scoped" {
		s.t.Fatal("source lookup missing budget")
	}
	return s.LazyStore.ListAllEscalationsLimited(ctx, n)
}

func TestHumanDecisionParticipant(t *testing.T) {
	for _, mode := range []string{"nil", "fresh", "recovered", "refused", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			f, task, e := parkedDecision(t)
			id := f.runs("pending")[0].ID
			svc := f.p.humanDecisions()
			store := &checkedDecisionStore{SQLiteStore: f.p.Store().(*sqlite.SQLiteStore), t: t}
			svc.Store = store
			svc.Runs.Inbox = checkedDecisionInbox{f.p.ownedEscStore, t}
			calls, done := 0, 0
			svc.Runs.Budget = func(ctx context.Context) (context.Context, context.CancelFunc) {
				if ctx.Value(decisionBudgetKey{}) != "caller" {
					t.Fatal("lost caller or nested budget")
				}
				calls++
				return context.WithValue(ctx, decisionBudgetKey{}, "scoped"), func() { done++ }
			}
			ctx := context.WithValue(t.Context(), decisionBudgetKey{}, "caller")
			v, err := svc.LookupRun(ctx, f.project, id)
			if err != nil || v.TaskID != task || v.Root != f.p.projectRootResolved || v.RunID != "run-one" || v.Metadata["run_id"] != v.RunID || v.PauseID != "pause-one" || v.Generation == "" || v.Fingerprint == "" || v.Options[0].Effect != "redirected" || v.State != "pending" {
				t.Fatalf("projection: %+v %v", v, err)
			}
			if _, err = svc.LookupRun(ctx, "other", id); !errors.Is(err, model.ErrNotFound) {
				t.Fatal("cross-project lookup", err)
			}
			if mode == "legacy" {
				saved, err := svc.AnswerLegacy(ctx, e.ID, "free text")
				if err != nil || saved.Answer != "free text" || store.writes != 2 || calls != 3 || done != calls {
					t.Fatal(saved, err, calls, done)
				}
				return
			}
			probe := &decisionProbe{t: t}
			if mode != "nil" {
				svc.Runs.Participant = probe
			}
			if mode == "refused" {
				probe.reject = errors.New("participant refused")
			}
			first, cancel := context.WithCancel(ctx)
			defer cancel()
			if mode == "recovered" {
				store.interrupt = cancel
			}
			answer, err := svc.AnswerHumanDecision(first, id, "choice_1", "check totals", "human")
			if mode == "refused" {
				if !errors.Is(err, probe.reject) || store.writes != 1 {
					t.Fatal(err)
				}
				var prepared int
				if err = store.DB().QueryRow("SELECT count(*) FROM human_decision_requests WHERE prepared_json IS NOT NULL").Scan(&prepared); err != nil || prepared != 0 {
					t.Fatal(err, prepared)
				}
				return
			}
			if mode == "recovered" {
				var recovery *service.RecoveryRequired
				if !errors.As(err, &recovery) || len(probe.finals) != 0 {
					t.Fatal(err)
				}
				answer, err = svc.AnswerHumanDecision(ctx, id, "choice_1", "check totals", "human")
			}
			if err != nil || answer.Answer.Effect != "redirected" {
				t.Fatal(answer, err)
			}
			replay, err := svc.AnswerHumanDecision(ctx, id, "choice_1", "check totals", "human")
			if err != nil || !reflect.DeepEqual(answer, replay) {
				t.Fatal(err, replay)
			}
			if mode != "nil" && (len(probe.finals) != 1 || string(probe.finals[0].Outcome) != mode) {
				t.Fatal(probe.finals)
			}
			terminal, err := svc.LookupRun(ctx, f.project, id)
			if err != nil || terminal.State != "answered" || calls != done || calls != store.reads {
				t.Fatal(terminal, err, calls, done, store.reads)
			}
		})
	}
}

func TestHumanDecisionCASRecovery(t *testing.T) {
	f, task, e := parkedDecision(t)
	id := f.runs("pending")[0].ID
	cmd := runChoice(id)
	f.dbExec("CREATE TEMP TRIGGER stop_commit BEFORE UPDATE OF resolved_at ON human_decision_requests BEGIN SELECT RAISE(ABORT,'lost local commit'); END")
	requireRecovery := func(a decisionArgs) {
		_, err := f.p.HandleRequest(t.Context(), "decisions", mustMarshal(t, a))
		pe := requireEscalationError(t, err, "FAILED_PRECONDITION")
		if pe.Details["error_kind"] != "decision_recovery_required" || pe.Details["request_id"] != id {
			t.Fatal(pe)
		}
	}
	requireRecovery(cmd)
	f.dbExec("DROP TRIGGER stop_commit")
	requireRecovery(decisionArgs{"action": "await", "request_id": id, "timeout_seconds": 0})
	pending := f.runs("pending")
	if len(pending) != 1 || !pending[0].RecoveryRequired {
		t.Fatal(pending)
	}
	if audit, kb := f.counts(id); audit != 0 || kb != 0 {
		t.Fatal(audit, kb)
	}
	before, err := f.p.store.GetTask(t.Context(), task)
	if err != nil || before.Status != model.TaskStatusEscalated {
		t.Fatal(before, err)
	}
	sources, err := f.p.escStore.ListAllEscalationsLimited(t.Context(), 0)
	if err != nil || len(sources) != 1 || sources[0].ResolvedAt == nil || sources[0].ID != e.ID {
		t.Fatal(sources, err)
	}
	other := runChoice(id)
	other["option"] = "choice_2"
	if got := f.code(other); got != "CONFLICT/decision_answer_conflict" {
		t.Fatalf("adopted same-label rival: %s", got)
	}
	if err = f.p.Close(); err != nil {
		t.Fatal(err)
	}
	f.p, err = New(f.path, WithProjectRoot(filepath.Dir(filepath.Dir(f.path))))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.p.Close() }()
	saved := f.write(cmd)
	if !reflect.DeepEqual(saved, f.write(cmd)) || len(f.search(f.project, id)) != 1 {
		t.Fatal("repeated recovery effects")
	}
	after, err := f.p.escStore.ListAllEscalationsLimited(t.Context(), 0)
	if err != nil || !reflect.DeepEqual(sources, after) {
		t.Fatal(after, err)
	}
}

func TestHumanDecisionReservationExclusion(t *testing.T) {
	for _, answerFirst := range []bool{true, false} {
		f, task, e := parkedDecision(t)
		store := f.p.Store().(*sqlite.SQLiteStore)
		c, err := store.DispatchAcceptanceContract(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		q := daemonproto.WorkSessionReserveParams{Version: 1, PreparationID: "operator-race", ExpectedProviderNamespace: c.ProviderNamespace, Begin: daemonproto.DispatchSessionBegin{TaskID: task, RepoRoot: f.p.projectRoot, ExecutionSource: "redispatch", AgentID: "dispatcher", Metadata: map[string]string{"escalation_id": e.ID}}}
		cmd := runChoice(f.runs("pending")[0].ID)
		if answerFirst {
			cmd["option"] = "record"
			f.write(cmd)
		}
		_, err = store.ReserveDispatchSession(t.Context(), q)
		if answerFirst {
			if err == nil {
				t.Fatal("reserved settled decision")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if got := f.code(cmd); got == "OK" {
			t.Fatal("stole reservation")
		}
		if len(f.runs("pending")) != 1 {
			t.Fatal("lost question")
		}
	}
}

func TestHumanDecisionPassiveRunBudget(t *testing.T) {
	f, _, _ := parkedDecision(t)
	id := f.runs("pending")[0].ID
	svc := f.p.humanDecisions()
	if _, err := svc.LookupRun(t.Context(), f.project, id); err != nil {
		t.Fatal(err)
	}
	scopes, released := 0, 0
	svc.Runs.Budget = func(ctx context.Context) (context.Context, context.CancelFunc) {
		if scopes != released {
			t.Fatal("budget spans snapshots")
		}
		scopes++
		return ctx, func() { released++ }
	}
	svc.Runs.Pending = func(context.Context, string) ([]*escalation.Escalation, error) {
		t.Fatal("passive wait drained outbox")
		return nil, nil
	}
	synctest.Test(t, func(t *testing.T) {
		result, err := svc.Await(t.Context(), id, 1)
		if err != nil || !result.TimedOut || scopes < 2 || released != scopes {
			t.Fatal(result, err, scopes, released)
		}
	})
}

func TestHumanDecisionUnboundHistory(t *testing.T) {
	f, task, _ := parkedDecision(t)
	store, err := escalation.NewStore(filepath.Join(f.p.projectRoot, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	old, err := store.CreateEscalation(t.Context(), &escalation.Escalation{TaskID: task, Question: "before upgrade", Options: []string{" ", "manual"}, Metadata: map[string]string{"run_id": "forged"}})
	if err != nil {
		t.Fatal(err)
	}
	rows := f.runs("pending")
	if len(rows) != 2 {
		t.Fatal(rows)
	}
	r := rows[1]
	if r.ID != storage.RunRequestID("inbox", old.ID) || r.RunID != "" || r.Options[0].Key != "choice_2" || r.Options[0].Effect != "recorded" {
		t.Fatal(r)
	}
	var alias escalation.Escalation
	cmd := decisionArgs{"action": "resolve_escalation", "escalation_id": old.ID, "answer": "  exact text  "}
	f.call("tasks", cmd, &alias)
	var replay escalation.Escalation
	f.call("tasks", cmd, &replay)
	if !reflect.DeepEqual(alias, replay) || alias.Answer != cmd["answer"] || alias.ResolvedBy != "operator" {
		t.Fatal(alias, replay)
	}
	result := f.await(r.ID, 0)
	if result.Request.Answer == nil || result.Request.Answer.Option != "record" || result.Request.Answer.Note != alias.Answer || len(f.search(f.project, r.ID)) != 1 {
		t.Fatal(result)
	}
	current, err := f.p.store.GetTask(t.Context(), task)
	if err != nil || current.Status != model.TaskStatusEscalated {
		t.Fatal(current, err)
	}
}

func TestHumanDecisionRunEvidence(t *testing.T) {
	for _, mode := range []string{"generation", "fingerprint", "duplicate", "knowledge"} {
		t.Run(mode, func(t *testing.T) {
			f, task, e := parkedDecision(t)
			id := f.runs("pending")[0].ID
			db := f.p.Store().(*sqlite.SQLiteStore)
			switch mode {
			case "generation":
				current, err := db.GetTask(t.Context(), task)
				if err != nil {
					t.Fatal(err)
				}
				title := "changed while parked"
				if _, err = db.UpdateTask(t.Context(), task, model.UpdateTaskData{Title: &title, ExpectedUpdatedAt: &current.UpdatedAt}); err != nil {
					t.Fatal(err)
				}
			case "duplicate":
				store, err := escalation.NewStore(filepath.Join(f.p.projectRoot, ".weft", "daemon.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = store.Close() }()
				if _, err = store.CreateEscalation(t.Context(), e); err != nil {
					t.Fatal(err)
				}
			case "fingerprint":
				f.dbExec("UPDATE human_decision_requests SET source_fingerprint='foreign'")
			case "knowledge":
				f.dbExec("CREATE TEMP TRIGGER stop_kb BEFORE INSERT ON decisions BEGIN SELECT RAISE(ABORT,'refused KB'); END")
			}
			before, err := db.GetTask(t.Context(), task)
			if err != nil {
				t.Fatal(err)
			}
			if code := f.code(runChoice(id)); code == "OK" {
				t.Fatal("unverified answer succeeded")
			}
			after, err := db.GetTask(t.Context(), task)
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatal(after, err)
			}
			pending, err := f.p.PendingEscalations(t.Context(), task)
			if err != nil || len(pending) == 0 {
				t.Fatal(pending, err)
			}
			if mode == "knowledge" {
				f.dbExec("DROP TRIGGER stop_kb")
				next := runChoice(id)
				next["option"] = "choice_2"
				if got := f.write(next); got.Answer.Option != "choice_2" {
					t.Fatal(got)
				}
			}
		})
	}
}

// A worker retains its registered root spelling. The answer service
// is scoped to the resolved directory.
func TestHumanDecisionWorkerRootAlias(t *testing.T) {
	for _, interrupted := range []bool{false, true} {
		name := "resolve"
		if interrupted {
			name = "recover"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			alias := filepath.Join(t.TempDir(), "worker")
			if err := os.Symlink(root, alias); err != nil {
				t.Fatal(err)
			}
			f, task, e := parkedDecisionAt(t, alias)
			svc := f.p.humanDecisions()
			id := storage.RunRequestID("pause", e.Metadata[storage.EscalationPauseIDKey])
			if svc.Runs.Root != root {
				t.Fatalf("owner root %q, want %q", svc.Runs.Root, root)
			}
			foreign := svc
			foreign.Runs.Root = t.TempDir()
			if _, err := foreign.LookupRun(ctx, f.project, id); !errors.Is(err, model.ErrConflict) {
				t.Fatalf("foreign owner: %v", err)
			}
			before, err := f.p.store.GetTask(ctx, task)
			if err != nil {
				t.Fatal(err)
			}
			const note = "Proceed after manual inspection"
			if interrupted {
				f.dbExec("CREATE TEMP TRIGGER stop_commit BEFORE UPDATE OF resolved_at ON human_decision_requests BEGIN SELECT RAISE(ABORT,'lost local commit'); END")
				_, err := svc.AnswerLegacy(ctx, e.ID, note)
				var recovery *service.RecoveryRequired
				if !errors.As(err, &recovery) {
					t.Fatalf("expected interrupted settlement: %v", err)
				}
				f.dbExec("DROP TRIGGER stop_commit")
				if pending := f.runs("pending"); len(pending) != 1 || pending[0].ID != id || !pending[0].RecoveryRequired {
					t.Fatalf("missing prepared answer: %+v", pending)
				}
			}
			got, err := svc.AnswerLegacy(ctx, e.ID, note)
			if err != nil {
				t.Fatalf("resolve worker escalation through root alias: %v", err)
			}
			if got.ID != e.ID || got.ResolvedAt == nil || got.Answer != note || got.ResolvedBy != "operator" {
				t.Fatalf("resolution: %+v", got)
			}
			after, err := f.p.store.GetTask(ctx, task)
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("record-only answer changed task: %+v / %v", after, err)
			}
		})
	}
}
