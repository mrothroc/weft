package service

import (
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestLocalOmega_WindowAndSparseEvidence(t *testing.T) {
	ctx := t.Context()
	svc, store := newPluginTestTaskService(t)
	project := createProjectForPluginTasks(t, store)
	task, err := svc.Create(ctx, model.CreateTask{ProjectID: project, Title: "omega"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.Claim(ctx, task.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	write := func(id, outcome, category string, attempt int) {
		t.Helper()
		r := executor.GateEvaluationRecord{TaskID: task.ID, GateName: "gate", Engine: "engine", EvaluationID: id, Outcome: outcome, Passed: outcome == "passed", Attempt: attempt, Violations: []gate.Violation{{Type: category}}}
		if err := svc.RecordGateEvaluation(ctx, task.ID, "owner", r); err != nil {
			t.Fatal(err)
		}
	}
	read := func(from, to time.Time) daemonproto.OmegaScore {
		t.Helper()
		out, err := svc.EngineOmega(ctx, daemonproto.MetricsParams{ProjectID: project, Engine: "engine"}, from, to)
		if err != nil {
			t.Fatal(err)
		}
		s, found := out["engine"]
		if !found {
			t.Fatal("missing sparse score")
		}
		return s
	}
	write("one", "rejected", "completeness", 2)
	rows, err := store.ListTaskProgress(ctx, storage.TaskProgressFilter{TaskID: task.ID})
	if err != nil || len(rows) == 0 {
		t.Fatal("missing audit", err)
	}
	at := rows[len(rows)-1].LoggedAt
	before := at.Add(-time.Nanosecond)
	for _, s := range []daemonproto.OmegaScore{read(at, at.Add(time.Hour)), read(at.Add(-OmegaWindow), before)} {
		if s.VerdictCount != 0 || s.FirstAttemptPassRate != nil || s.Stable || s.Omega != 0 {
			t.Fatalf("empty window %+v", s)
		}
	}
	if s := read(before, at); s.SampleSize != 1 || s.Omega != 0 || s.Stable || s.FirstAttemptPassRate != nil {
		t.Fatalf("one sample %+v", s)
	}
	write("one", "rejected", "completeness", 2)
	write("two", "rejected", " COMPLETENESS ", 2)
	write("three", "rejected", "unclassified", 1)
	write("four", "passed", "", 1)
	for _, outcome := range []string{"error", "not_applicable", "unavailable"} {
		write(outcome, outcome, "testing", 1)
	}
	s := read(before, time.Now())
	if s.SampleSize != 2 || s.Pairs != 1 || s.Omega != 1 || s.Stable || s.VerdictCount != 4 || s.FirstAttemptCount != 2 || s.FirstAttemptPassRate == nil || *s.FirstAttemptPassRate != .5 {
		t.Fatalf("mixed verdicts %+v", s)
	}
	write("two", "rejected", "style", 2)
	if _, err := svc.EngineOmega(ctx, daemonproto.MetricsParams{}, before, time.Now()); err == nil {
		t.Fatal("conflicting replay accepted")
	}
}
