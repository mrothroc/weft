package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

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
