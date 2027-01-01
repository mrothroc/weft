package pluginserver

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestDaemonMetrics_ServesHandComputedOmega(t *testing.T) {
	ctx := t.Context()
	_, svc, store, a := newSchedulerGateEvalBackend(t)
	p, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	reg := NewRegistry()
	if _, err = RegisterDaemonDispatchMCPHandlers(reg, p); err != nil {
		t.Fatal(err)
	}
	seed := func(t *testing.T, project, engine, modelName, g string, sets ...string) {
		id := newSchedulerGateEvalTask(t, ctx, svc, project, engine+modelName+g, "owner")
		for i, set := range sets {
			r := executor.GateEvaluationRecord{SchemaVersion: 1, TaskID: id, EvaluationID: fmt.Sprint(i), Engine: engine, Model: modelName, GateName: g, Attempt: 1, Outcome: "rejected"}
			if strings.HasPrefix(set, "2") {
				r.Attempt = 2
				set = set[1:]
			}
			if set == "pass" {
				r.Outcome = "passed"
				r.Passed = true
			} else {
				for _, c := range strings.Fields(set) {
					r.Violations = append(r.Violations, gate.Violation{Type: c})
				}
			}
			if err := svc.RecordGateEvaluation(ctx, id, "owner", r); err != nil {
				t.Fatal(err)
			}
		}
	}
	check := func(t *testing.T, project, e, m string, n int, omega, rate float64, stable bool) {
		t.Helper()
		params := map[string]string{"engine": e, "model": m, "gate_name": "G"}
		if project != "" {
			params["project_id"] = project
		}
		raw, _ := json.Marshal(params)
		out, err := reg.HandleRequest(ctx, "test", "daemon", "metrics", raw)
		if err != nil {
			t.Fatal(err)
		}
		var scores map[string]struct {
			Omega  float64
			Stable bool
			Rate   *float64 `json:"first_attempt_pass_rate"`
			N      int      `json:"sample_size"`
			Pairs  int
		}
		if err := json.Unmarshal(out, &scores); err != nil {
			t.Fatal(err)
		}
		s := scores[e]
		if s.Rate == nil || *s.Rate != rate || math.Abs(s.Omega-omega) > 1e-12 || s.N != n || s.Pairs != n*(n-1)/2 || s.Stable != stable {
			t.Fatalf("params %s: %s", raw, out)
		}
	}
	seed(t, a, "E1", "M1", "G", "security SECURITY", "security", "security", "2testing security", "2security testing", "pass", "pass", "2pass")
	seed(t, a, "E2", "M2", "G", "security", "testing", "security", "testing", "pass")
	seed(t, a, "E1", "other", "G", "testing")
	seed(t, a, "E1", "M1", "other", "testing")
	check(t, a, "E1", "M1", 5, .7, .4, true)
	check(t, a, "E2", "M2", 4, 1.0/3, .2, false)
	t.Run("ProjectIsolationAndOmittedProject", func(t *testing.T) {
		b, err := store.CreateProject(ctx, model.CreateProject{Name: "other"})
		if err != nil {
			t.Fatal(err)
		}
		seed(t, b.ID, "E1", "M1", "G", "testing", "testing", "testing", "testing", "testing")
		check(t, a, "E1", "M1", 5, .7, .4, true)
		check(t, b.ID, "E1", "M1", 5, 1, 0, true)
		check(t, "", "E1", "M1", 10, 22.0/45, .2, true)
	})
}

func TestOmegaSince(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for value, days := range map[string]int{"": 30, "7d": 7, "24h": 1, "2026-11-30T01:00:00+01:00": 1} {
		if got, ok := omegaSince(value, now); !ok || !got.Equal(now.AddDate(0, 0, -days)) {
			t.Errorf("%s: got %v %t", value, got, ok)
		}
	}
	for _, value := range []string{"0d", "-1h", "2d garbage", "999999999d"} {
		if _, ok := omegaSince(value, now); ok {
			t.Errorf("accepted %s", value)
		}
	}
}

func TestDaemonMetrics_EffortSelector(t *testing.T) {
	ctx := t.Context()
	_, svc, store, project := newSchedulerGateEvalBackend(t)
	p, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	reg := NewRegistry()
	if _, err := RegisterDaemonDispatchMCPHandlers(reg, p); err != nil {
		t.Fatal(err)
	}
	task := newSchedulerGateEvalTask(t, ctx, svc, project, "effort", "owner")
	for _, effort := range []string{"high", "medium"} {
		r := executor.GateEvaluationRecord{SchemaVersion: 2, TaskID: task, EvaluationID: effort, Engine: "e", Model: "m", GateName: "g", Effort: effort, Attempt: 1, Outcome: "rejected", Violations: []gate.Violation{{Type: "a"}}}
		if err := svc.RecordGateEvaluation(ctx, task, "owner", r); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []string{`null`, `""`, `" "`, `7`} {
		if _, err := reg.HandleRequest(ctx, "test", "daemon", "metrics", json.RawMessage(`{"effort":`+bad+`}`)); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
	for _, effort := range []string{"", "high"} {
		raw, err := json.Marshal(daemonproto.MetricsParams{Engine: "e", Model: "m", GateName: "g", Effort: effort})
		if err != nil {
			t.Fatal(err)
		}
		out, err := reg.HandleRequest(ctx, "test", "daemon", "metrics", raw)
		if err != nil {
			t.Fatal(err)
		}
		var scores map[string]daemonproto.EngineMetrics
		if err := json.Unmarshal(out, &scores); err != nil {
			t.Fatal(err)
		}
		s := scores["e"]
		if effort == "" {
			if len(s.Groups) != 2 || s.SampleSize != 0 {
				t.Fatalf("listing %s", out)
			}
		} else if s.Effort != "high" || s.SampleSize != 1 || len(s.Groups) != 0 {
			t.Fatalf("high %s", out)
		}
	}
}

func TestDaemonMetrics_ScorecardSinceWindowAndUnknownProject(t *testing.T) {
	ctx := t.Context()
	_, svc, store, project := newSchedulerGateEvalBackend(t)
	p, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	reg := NewRegistry()
	if _, err := RegisterDaemonDispatchMCPHandlers(reg, p); err != nil {
		t.Fatal(err)
	}
	task := newSchedulerGateEvalTask(t, ctx, svc, project, "scorecard-window", "owner")
	for i, id := range []string{"old", "new"} {
		if err := svc.RecordGateEvaluation(ctx, task, "owner", executor.GateEvaluationRecord{
			SchemaVersion: 2, TaskID: task, EvaluationID: id, Engine: "engine", Model: "m", Effort: "high",
			GateName: "g", Attempt: 1, Outcome: "rejected", Violations: []gate.Violation{{Type: id}},
		}); err != nil {
			t.Fatalf("record %d: %v", i, err)
		}
	}
	rows, err := store.ListTaskProgress(ctx, storage.TaskProgressFilter{TaskID: task})
	if err != nil || len(rows) < 2 {
		t.Fatalf("progress rows = %v err=%v", rows, err)
	}
	oldStamp := timefmt.Format(time.Now().Add(-72 * time.Hour))
	if _, err := store.DB().Exec(`UPDATE task_progress SET logged_at=? WHERE id=?`, oldStamp, rows[0].ID); err != nil {
		t.Fatal(err)
	}
	params, _ := json.Marshal(map[string]any{"project_id": project, "since": "24h"})
	out, err := reg.HandleRequest(ctx, "test", "daemon", "metrics", params)
	if err != nil {
		t.Fatal(err)
	}
	var scores map[string]daemonproto.EngineMetrics
	if err := json.Unmarshal(out, &scores); err != nil {
		t.Fatal(err)
	}
	groups := scores["engine"].Groups
	if len(groups) != 1 || groups[0].VerdictCount != 1 || groups[0].Effort != "high" || groups[0].Model != "m" || groups[0].GateName != "g" {
		t.Fatalf("windowed groups = %+v; raw=%s", groups, out)
	}
	if _, err := reg.HandleRequest(ctx, "test", "daemon", "metrics", json.RawMessage(`{"since":"garbage"}`)); err == nil {
		t.Fatal("malformed since accepted")
	}
	unknown, _ := json.Marshal(map[string]any{"project_id": "missing-project"})
	if _, err := reg.HandleRequest(ctx, "test", "daemon", "metrics", unknown); err == nil || !strings.Contains(err.Error(), "project missing-project not found") {
		t.Fatalf("unknown project err = %v", err)
	}
}
