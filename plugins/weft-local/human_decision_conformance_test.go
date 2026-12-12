package weftlocal

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	hd "wefthq.dev/weft/sdlc-contract/humandecision"
)

func TestHumanDecisionConformance(t *testing.T) {
	hd.RunConformance(t, humanDecisionAdapter{})
}

type humanDecisionAdapter struct{}

func (humanDecisionAdapter) Observe(ct hd.ConformanceT, s hd.Scenario) (out hd.Observation) {
	t := ct.(*testing.T)
	switch s.ID {
	case "scoped-list", "run", "protected-run", "legacy":
		return observeRun(t, s)
	}
	f := newDecisionFixture(t, s)
	switch s.ID {
	case "version":
		cmd := f.request()
		cmd["contract_version"] = 2
		out.Codes = []string{f.code(cmd)}
		cmd["contract_version"] = 1
		out.Version = f.write(cmd).ContractVersion
		out.PendingCount = f.pending()
		return
	case "invalid":
		for _, bad := range []decisionArgs{
			{"question": " "}, {"options": []decisionArgs{}},
			{"options": []decisionArgs{{"key": "a", "label": "A"}, {"key": "a", "label": "B"}}},
			{"options": []decisionArgs{{"key": "", "label": "blank"}}},
			{"subject_kind": "run"}, {"subject_kind": "release"},
		} {
			cmd := f.request()
			for k, v := range bad {
				cmd[k] = v
			}
			out.Codes = append(out.Codes, f.code(cmd))
		}
		out.PendingCount = f.pending()
		return
	}
	original := f.write(f.request())
	id := original.ID
	cmd := f.answer(id)
	switch s.ID {
	case "create":
		out.State = original.State
		for _, o := range original.Options {
			out.Keys = append(out.Keys, o.Key)
		}
		out.Identified = id != "" && original.Project == f.project && original.Subject == "project" && original.Question == s.Question && reflect.DeepEqual(original.Options, s.Options) && reflect.DeepEqual(original, f.await(id, 0).Request)
		out.Attributed = original.RequestedBy != ""
		out.Timestamped = validDecisionTime(original.Created) && original.Updated == original.Created
	case "bad-answer":
		missing := f.answer(id)
		delete(missing, "decided_by")
		out.Codes = []string{f.code(f.answer("absent")), f.code(missing)}
		for _, bad := range []string{"unknown", "Second"} {
			cmd["option"] = bad
			out.Codes = append(out.Codes, f.code(cmd))
		}
		out.Unchanged = reflect.DeepEqual(original, f.await(id, 0).Request)
	case "wait-answer":
		v, w := f.concurrent(id, cmd)
		if v.Answer == nil {
			t.Fatal("missing answer")
		}
		a := v.Answer
		out.State, out.Option, out.Note, out.DecidedBy = v.State, a.Option, a.Note, a.Role
		out.AwaitState = w.Request.State
		if w.Request.Answer != nil {
			out.AwaitOption = w.Request.Answer.Option
		}
		out.Identified = id != "" && a.ID == id && v.ID == id
		out.Attributed = a.Actor == "operator"
		out.Timestamped = validDecisionTime(a.Time) && a.Time == v.Updated && v.Created == original.Created
		out.SameReceipt = reflect.DeepEqual(v, w.Request)
		out.Linked = a.Knowledge != ""
	case "wait-timeout":
		out.Timeouts = []bool{f.await(id, 0).TimedOut}
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			copy := *f
			copy.t = t
			w := copy.await(id, 2)
			out.Timeouts = append(out.Timeouts, w.TimedOut)
			if time.Since(start) != 2*time.Second {
				t.Fatal("wrong timeout")
			}
			out.State = w.Request.State
		})
		out.Codes = []string{f.cancelWait(id)}
		out.Unchanged = reflect.DeepEqual(original, f.await(id, 0).Request)
	case "replay":
		before := f.write(cmd)
		if err := f.p.Close(); err != nil {
			t.Fatal(err)
		}
		f.p = openDecisionPlugin(t, f.path)
		out.SameReceipt = reflect.DeepEqual(before, f.write(cmd))
		out.AuditCount, out.KnowledgeCount = f.counts(id)
	case "conflict":
		before := f.write(cmd)
		other := f.answer(id)
		other["option"] = "first"
		cmd["note"] = "changed"
		out.Codes = []string{f.code(other), f.code(cmd)}
		out.Unchanged = reflect.DeepEqual(before, f.await(id, 0).Request)
		_, out.KnowledgeCount = f.counts(id)
	case "race":
		return f.race(id)
	case "cancel":
		cancel := decisionArgs{"action": "cancel", "request_id": id, "note": "changed scope"}
		v, w := f.concurrent(id, cancel)
		out.State, out.AwaitState = v.State, w.Request.State
		out.SameReceipt = v.Cancellation != nil && v.Cancellation.Actor == "operator" && v.Cancellation.Note == "changed scope" && validDecisionTime(v.Cancellation.Time) && reflect.DeepEqual(v, w.Request) && reflect.DeepEqual(v, f.write(cancel))
		out.Codes = []string{f.code(cmd)}
		_, out.KnowledgeCount = f.counts(id)
		other := f.write(f.request()).ID
		f.write(f.answer(other))
		cancel["request_id"] = other
		out.Codes = append(out.Codes, f.code(cancel))
	case "knowledge":
		v := f.write(cmd)
		items := f.search(f.project, id)
		out.KnowledgeCount = len(items)
		out.ForeignCount = len(f.search(f.newProject("foreign"), id))
		if len(items) == 1 && v.Answer != nil {
			out.Linked = v.Answer.Knowledge == items[0].ID && strings.Contains(items[0].Title, "["+id+"] "+v.Answer.Option)
			out.Option = v.Answer.Option
		}
	case "interrupted":
		f.dbExec("CREATE TEMP TRIGGER refuse_decision BEFORE INSERT ON decisions BEGIN SELECT RAISE(ABORT, 'test KB failure'); END")
		if f.code(cmd) != "OK" {
			out.Codes = []string{"refused"}
		}
		f.dbExec("DROP TRIGGER refuse_decision")
		out.Unchanged = reflect.DeepEqual(original, f.await(id, 0).Request)
		out.State = f.write(cmd).State
		out.AuditCount, out.KnowledgeCount = f.counts(id)
	default:
		t.Fatalf("missing provider scenario %s", s.ID)
	}
	return
}

func validDecisionTime(s string) bool {
	v, err := timefmt.Parse(s)
	return err == nil && !v.IsZero() && timefmt.Format(v) == s
}

func (f *decisionFixture) pending() int {
	var page struct{ Items []decisionView }
	f.call("decisions", decisionArgs{"action": "list", "view": "requests", "project_id": f.project}, &page)
	return len(page.Items)
}

func (f *decisionFixture) counts(id string) (int, int) {
	var n int
	err := f.p.Store().(*sqlite.SQLiteStore).DB().QueryRow("SELECT count(*) FROM human_decision_requests WHERE request_id=? AND state='answered' AND knowledge_decision_id IS NOT NULL AND actor<>'' AND decided_at IS NOT NULL", id).Scan(&n)
	if err != nil {
		f.t.Fatal(err)
	}
	return n, len(f.search(f.project, id))
}

func (f *decisionFixture) race(id string) (out hd.Observation) {
	peer := openDecisionPlugin(f.t, f.path)
	start := make(chan struct{})
	type response struct {
		code string
		raw  json.RawMessage
	}
	results := make(chan response, 2)
	for i, p := range []*Plugin{f.p, peer} {
		cmd := f.answer(id)
		cmd["option"] = f.scenario.Options[i].Key
		raw := mustMarshal(f.t, cmd)
		go func() {
			<-start
			v, err := p.HandleRequest(f.t.Context(), "decisions", raw)
			results <- response{decisionCode(err), v}
		}()
	}
	close(start)
	var winner decisionView
	for range 2 {
		r := <-results
		out.Codes = append(out.Codes, r.code)
		if r.code == "OK" {
			if err := json.Unmarshal(r.raw, &winner); err != nil {
				f.t.Fatal(err)
			}
		}
	}
	slices.Sort(out.Codes)
	slices.Reverse(out.Codes)
	saved := f.await(id, 0).Request
	out.State = saved.State
	out.SameReceipt = reflect.DeepEqual(winner, saved)
	out.AuditCount, out.KnowledgeCount = f.counts(id)
	return
}

func parkedDecision(t *testing.T) (*decisionFixture, string, *escalation.Escalation) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return parkedDecisionAt(t, root)
}

func parkedDecisionAt(t *testing.T, root string) (*decisionFixture, string, *escalation.Escalation) {
	t.Helper()
	if err := os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, ".weft", "sdlc.db")
	db, err := sqlite.New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	plugin, err := New("", WithStore(db), WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = plugin.Close() })
	f := &decisionFixture{p: plugin, t: t, path: path, scenario: hd.Scenario{Question: "Other", Options: []hd.Option{{Key: "first", Label: "OK"}}}}
	f.project = f.newProject("runs")
	svc := service.NewTaskService(service.DepsFromFullStore(db), service.WithEscalationPauseStore(db))
	task, err := svc.Create(t.Context(), model.CreateTask{ProjectID: f.project, Title: "parked task"})
	if err != nil {
		t.Fatal(err)
	}
	_, intent, err := storage.FreezeEscalationIntent(task.ID, root, "pause-one", executor.EscalationEvent{Question: "Continue?", Options: []string{"yes", "yes"}, Metadata: map[string]string{"run_id": "run-one"}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.PauseTaskWithEscalation(t.Context(), task.ID, service.TaskPauseEscalationCommand{Reason: "operator required", ChangedBy: "runner", Force: true, Pending: intent})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := plugin.PendingEscalations(t.Context(), task.ID)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	return f, task.ID, rows[0]
}
func (f *decisionFixture) runs(state string) []model.HumanDecisionRequest {
	var page struct{ Items []model.HumanDecisionRequest }
	f.call("decisions", decisionArgs{"action": "list", "view": "requests", "subject_kind": "run", "state": state, "project_id": f.project}, &page)
	return page.Items
}
func runChoice(id string) decisionArgs {
	return decisionArgs{"action": "answer", "request_id": id, "option": "choice_1", "note": "check totals", "decided_by": "human"}
}
func TestEscalationAnsweredThroughDecisionsResumesRun(t *testing.T) {
	out := observeRun(t, hd.Scenario{ID: "run"})
	if out.RedirectCount != 1 || !out.SameReceipt || out.State != "answered" || !out.Identified || out.PendingCount != 0 {
		t.Fatalf("redirect: %+v", out)
	}
}
func observeRun(t *testing.T, scenario hd.Scenario) (out hd.Observation) {
	f, task, e := parkedDecision(t)
	ctx := t.Context()
	rows := f.runs("pending")
	if len(rows) != 1 {
		t.Fatal(rows)
	}
	id := rows[0].ID
	cmd := runChoice(id)
	switch scenario.ID {
	case "run":
		again := f.runs("pending")
		if len(again) != 1 || again[0].ID != id {
			t.Fatal("duplicate delivery", again)
		}
		first := f.write(cmd)
		out.State = first.State
		out.Identified = first.ID == id && first.Subject == "run" && first.Project == f.project && first.Answer != nil && first.Answer.Effect == "redirected"
		out.SameReceipt = reflect.DeepEqual(first, f.write(cmd))
		current, err := f.p.store.GetTask(ctx, task)
		if err != nil {
			t.Fatal(err)
		}
		if current.Status != model.TaskStatusInProgress || current.ClaimedBy != "operator" || current.AssignedTo != "operator" {
			t.Fatalf("task not redirected: %+v", current)
		}
		if err = f.p.Store().(*sqlite.SQLiteStore).DB().QueryRow("SELECT count(*) FROM task_status_log WHERE task_id=? AND to_status='in_progress'", task).Scan(&out.RedirectCount); err != nil {
			t.Fatal(err)
		}
		out.AuditCount, out.KnowledgeCount = f.counts(id)
		saved, err := f.p.escStore.ListAllEscalationsLimited(ctx, 0)
		if err != nil || len(saved) != 1 || saved[0].Answer != "yes\ncheck totals" || saved[0].ResolvedBy != "operator" {
			t.Fatal(saved, err)
		}
		pending, err := f.p.PendingEscalations(ctx, task)
		if err != nil {
			t.Fatal(err)
		}
		out.PendingCount = len(pending)
	case "protected-run":
		out.Codes = []string{f.code(decisionArgs{"action": "cancel", "request_id": id})}
		before, err := f.p.services.entity.Tasks.TransitionTask(ctx, task, service.TaskTransitionCommand{Status: model.TaskStatusTodo, Force: true, ChangedBy: "other", Reason: "stale"})
		if err != nil {
			t.Fatal(err)
		}
		if f.code(cmd) != "OK" {
			out.Codes = append(out.Codes, "refused")
		}
		after, err := f.p.store.GetTask(ctx, task)
		if err != nil {
			t.Fatal(err)
		}
		out.Unchanged = reflect.DeepEqual(before, after) && len(f.runs("pending")) == 1
		out.AuditCount, out.KnowledgeCount = f.counts(id)
	case "legacy":
		store, err := escalation.NewStore(filepath.Join(f.p.projectRoot, ".weft", "daemon.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = store.Close() }()
		old, err := store.CreateEscalation(ctx, &escalation.Escalation{TaskID: task, Question: "history"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = store.ResolveEscalation(ctx, old.ID, "prior", "historian"); err != nil {
			t.Fatal(err)
		}
		var alias escalation.Escalation
		f.call("tasks", decisionArgs{"action": "resolve_escalation", "id": e.ID, "answer": "raw choice_1"}, &alias)
		var page struct {
			Items []struct {
				ID         string `json:"request_id"`
				State      string
				Legacy     bool
				Historical *escalation.Escalation `json:"legacy_resolution"`
				Answer     *model.DecisionAnswerReceipt
			}
		}
		f.call("decisions", decisionArgs{"action": "list", "view": "requests", "project_id": f.project, "state": "answered"}, &page)
		for _, r := range page.Items {
			if r.ID == id {
				out.State = r.State
				out.Attributed = alias.Answer == "raw choice_1" && alias.ResolvedBy == "operator" && r.Answer != nil && r.Answer.Option == "record"
			} else {
				out.Codes = []string{f.code(runChoice(r.ID))}
				saved, err := store.GetEscalation(ctx, old.ID)
				if err != nil {
					t.Fatal(err)
				}
				out.Unchanged = r.Legacy && r.Answer == nil && r.Historical != nil && r.Historical.Answer == "prior" && r.Historical.ResolvedBy == "historian" && saved.Answer == "prior"
			}
		}
		current, err := f.p.store.GetTask(ctx, task)
		if err != nil || current.Status != model.TaskStatusEscalated {
			t.Fatal(current, err)
		}
	case "scoped-list":
		project := f.write(f.request())
		f.dbExec("UPDATE human_decision_requests SET created_at='" + rows[0].CreatedAt + "' WHERE subject_kind='project'")
		ask := f.request()
		ask["project_id"] = f.newProject("elsewhere")
		f.write(ask)
		var ids []string
		for n := range 3 {
			var page struct{ Items []decisionView }
			f.call("decisions", decisionArgs{"action": "list", "view": "requests", "project_id": f.project, "limit": 1, "offset": n}, &page)
			for _, r := range page.Items {
				ids = append(ids, r.ID)
				out.Keys = append(out.Keys, r.Subject)
				if r.Project != f.project {
					out.ForeignCount++
				}
			}
		}
		out.Ordered = slices.Equal(ids, []string{project.ID, id})
	}
	return
}
