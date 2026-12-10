package sqlite

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestTaskWSJFOrderAndNumericParity(t *testing.T) {
	store := newTestStore(t)
	ctx := t.Context()
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Planning"})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 2, 3, 0, 0, 0, 0, time.UTC)
	for i, row := range []struct {
		id                             string
		value, criticality, risk, size any
		scoreBy, scoreAt               any
	}{
		{"highest", 10, 9, 9, 1, "planner", timefmt.Format(at)},
		{"tie-b", 4, 4, 4, 3, "planner", timefmt.Format(at)},
		{"tie-a", 2, 2, 4, 2, "planner", timefmt.Format(at)},
		{"bad-timestamp", 10, 10, 10, 1, "planner", "invalid"},
		{"unscored-b", nil, nil, nil, nil, nil, nil},
		{"unscored-a", nil, nil, nil, nil, nil, nil},
	} {
		created := timefmt.Format(at.Add(time.Duration(i) * time.Second))
		_, err := store.DB().Exec(`INSERT INTO tasks(id,project_id,title,created_at,updated_at,
			wsjf_user_value,wsjf_time_criticality,wsjf_risk_reduction,wsjf_job_size,wsjf_scored_by,wsjf_scored_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?)`, row.id, project.ID, row.id, created, created, row.value, row.criticality, row.risk, row.size, row.scoreBy, row.scoreAt)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		order         storage.TaskOrder
		limit, offset int
		want          []string
	}{
		{storage.TaskOrderWSJF, 2, 0, []string{"highest", "tie-a"}},
		{storage.TaskOrderWSJF, 0, 2, []string{"tie-b", "unscored-a", "unscored-b"}},
		{storage.TaskOrderCreatedAt, 0, 0, []string{"unscored-a", "unscored-b", "tie-a", "tie-b", "highest"}},
	} {
		tasks, err := store.ListTasks(ctx, storage.TaskFilter{ProjectID: project.ID, OrderBy: test.order, Limit: test.limit, Offset: test.offset})
		var isolated *TaskIsolationError
		if !errors.As(err, &isolated) || len(isolated.IsolatedTasks) != 1 || isolated.IsolatedTasks[0].TaskID != "bad-timestamp" {
			t.Fatalf("expected score timestamp isolation: %v", err)
		}
		got := make([]string, len(tasks))
		for i, task := range tasks {
			got[i] = task.ID
		}
		if !reflect.DeepEqual(got, test.want) {
			t.Fatalf("%s page at %d = %v, want %v", test.order, test.offset, got, test.want)
		}
	}

	rows, err := store.DB().Query(`WITH RECURSIVE
		cost(n) AS (VALUES(3) UNION ALL SELECT n+1 FROM cost WHERE n<30),
		size(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM size WHERE n<10)
		SELECT wsjf_user_value+2, wsjf_job_size, ` + taskWSJFOrder + `
		FROM (SELECT cost.n-2 AS wsjf_user_value, 1 AS wsjf_time_criticality,
			1 AS wsjf_risk_reduction, size.n AS wsjf_job_size FROM cost CROSS JOIN size)`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var sum, size, got int
		if err := rows.Scan(&sum, &size, &got); err != nil {
			t.Fatal(err)
		}
		want := model.WSJFHundredths(model.WSJFFactors{UserValue: sum - 2, TimeCriticality: 1, RiskReduction: 1, JobSize: size})
		if got != want {
			t.Fatalf("sum=%d size=%d: SQL=%d Go=%d", sum, size, got, want)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}
