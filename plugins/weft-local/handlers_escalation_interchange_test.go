package weftlocal

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/pkg/syncinterchange"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

func rootEscalationEnvelope() syncinterchange.Envelope {
	env := importTxnFailureEnvelope(true)
	env.Knowledge = nil
	resolved := time.Date(2026, 6, 17, 12, 0, 0, 0, time.UTC)
	env.Escalations[0].Metadata = map[string]string{"source": "root-test"}
	row := env.Escalations[0]
	row.SourceID = "resolved"
	row.ResolvedAt = &resolved
	row.Answer = "Approved after inspection"
	row.ResolvedBy = "reviewer"
	env.Escalations = append(env.Escalations, row)
	return env
}

func exportRootEscalations(t *testing.T, p *Plugin) syncinterchange.Envelope {
	t.Helper()
	path := filepath.Join(t.TempDir(), "export.json")
	if _, err := p.HandleRequest(t.Context(), "export", mustMarshal(t, map[string]any{"action": "export", "output": path})); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	env, err := syncinterchange.Unmarshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestRootEscalationInterchangeColdAndEmpty(t *testing.T) {
	p, path := rootEscalationPlugin(t)
	if got := exportRootEscalations(t, p); len(got.Escalations) != 0 {
		t.Fatal(got.Escalations)
	}
	noRootEscalationFiles(t, path)
	input := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(input, []byte(`{"version":"invalid"}`), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := p.handleImportInterchange(t.Context(), importInterchangeParams{File: input})
	requireEscalationCode(t, err, "INVALID_PARAMS")
	noRootEscalationFiles(t, path)
	env := rootEscalationEnvelope()
	env.Escalations = nil
	if _, err = p.handleImportInterchange(t.Context(), importInterchangeParams{File: writeImportEnvelopeFileForTxnTest(t, env)}); err != nil {
		t.Fatal(err)
	}
	noRootEscalationFiles(t, path)
}

func TestRootEscalationInterchangeRoundTripAndConsistentReplay(t *testing.T) {
	p, path := rootEscalationPlugin(t)
	env := rootEscalationEnvelope()
	input := writeImportEnvelopeFileForTxnTest(t, env)
	raw, err := p.handleImportInterchange(t.Context(), importInterchangeParams{File: input})
	if err != nil {
		t.Fatal(err)
	}
	first := unmarshalImportTxnResult(t, raw)
	if first.Unsupported.Escalations != 0 || first.Imported != 4 {
		t.Fatalf("import=%+v", first)
	}
	if _, err = os.Stat(path); err != nil {
		t.Fatal(err)
	}
	writer, err := escalation.NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Close() }()
	if _, err = writer.CreateEscalation(t.Context(), &escalation.Escalation{TaskID: "outside-export-graph", Question: "Exclude?"}); err != nil {
		t.Fatal(err)
	}
	exported := exportRootEscalations(t, p)
	if len(exported.Escalations) != 2 {
		t.Fatalf("exported=%+v", exported.Escalations)
	}
	for i, want := range env.Escalations {
		got := exported.Escalations[i]
		if got.SourceID != want.SourceID || !got.CreatedAt.Equal(want.CreatedAt) || !reflect.DeepEqual(got.Metadata, want.Metadata) || got.TaskSourceID != first.SourceToTarget[want.TaskSourceID] || got.Answer != want.Answer || got.ResolvedBy != want.ResolvedBy || !reflect.DeepEqual(got.ResolvedAt, want.ResolvedAt) {
			t.Fatalf("fidelity: got=%+v want=%+v", got, want)
		}
	}
	// The refusal must distinguish an incomplete historical replay from a consistent one.
	raw, err = p.handleImportInterchange(t.Context(), importInterchangeParams{File: input})
	if err != nil {
		t.Fatalf("consistent replay refused: %v", err)
	}
	again := unmarshalImportTxnResult(t, raw)
	if !again.AlreadyImported || again.Imported != 0 || !reflect.DeepEqual(again.SourceToTarget, first.SourceToTarget) {
		t.Fatalf("replay=%+v", again)
	}
	rows, err := p.escStore.ListAllEscalationsLimited(t.Context(), 10)
	if err != nil || len(rows) != 3 {
		t.Fatalf("duplicated rows: %v %v", rows, err)
	}
	// Pending-only task filtering and empty-list normalization after resolving.
	task := first.SourceToTarget[env.Tasks[0].SourceID]
	body, err := p.HandleRequest(t.Context(), "tasks", mustMarshal(t, map[string]any{"action": "list_escalations", "task_id": task}))
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Data []escalation.Escalation `json:"data"`
	}
	if err = json.Unmarshal(body, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Data) != 1 || list.Data[0].ID != env.Escalations[0].SourceID {
		t.Fatalf("pending filter: %s", body)
	}
	if _, err = p.HandleRequest(t.Context(), "tasks", mustMarshal(t, map[string]any{"action": "resolve_escalation", "id": list.Data[0].ID, "answer": "Approved after inspection"})); err != nil {
		t.Fatal(err)
	}
	body, err = p.HandleRequest(t.Context(), "tasks", mustMarshal(t, map[string]any{"action": "list_escalations", "task_id": task}))
	if err != nil || string(body) != "{\"data\":[]}" {
		t.Fatalf("resolved filter: %s %v", body, err)
	}
	_, err = p.HandleRequest(t.Context(), "tasks", mustMarshal(t, map[string]any{"action": "resolve_escalation", "id": "missing", "answer": "Approved after inspection"}))
	requireEscalationCode(t, err, "NOT_FOUND")
}

func TestRootEscalationInterchangeHistoricalRepairRefusal(t *testing.T) {
	db := filepath.Join(t.TempDir(), "sdlc.db")
	seed, err := storeinit.OpenSQLite(db, "", false)
	if err != nil {
		t.Fatal(err)
	}
	old, err := New("", WithStore(seed))
	if err != nil {
		t.Fatal(err)
	}
	env := rootEscalationEnvelope()
	input := writeImportEnvelopeFileForTxnTest(t, env)
	raw, err := old.handleImportInterchange(t.Context(), importInterchangeParams{File: input})
	if err != nil {
		t.Fatal(err)
	}
	first := unmarshalImportTxnResult(t, raw)
	if first.Unsupported.Escalations != 2 {
		t.Fatal(first)
	}
	if err = old.Close(); err != nil {
		t.Fatal(err)
	}
	p, err := New(db, WithProjectRoot(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	_, err = p.handleImportInterchange(t.Context(), importInterchangeParams{File: input})
	pe := requireEscalationError(t, err, "FAILED_PRECONDITION")
	if pe.Message != "prior import omitted escalation records; reconcile the earlier import before retrying" || pe.Details["manual_repair_required"] != true || !reflect.DeepEqual(pe.Details["missing_escalation_source_ids"], []string{"esc-rollback", "resolved"}) {
		t.Fatalf("refusal=%+v", pe)
	}
	tasks, err := p.store.ListTasks(t.Context(), storage.TaskFilter{})
	if err != nil || len(tasks) != 1 {
		t.Fatalf("main graph duplicated: %v %v", tasks, err)
	}
	rows, err := p.escStore.ListAllEscalationsLimited(t.Context(), 10)
	if err != nil || len(rows) != 0 {
		t.Fatalf("unexpected repair: %v %v", rows, err)
	}
}

func TestRootEscalationInterchangeRollback(t *testing.T) {
	p, _ := rootEscalationPlugin(t)
	env := importTxnFailureEnvelope(true)
	_, err := p.handleImportInterchange(t.Context(), importInterchangeParams{File: writeImportEnvelopeFileForTxnTest(t, env)})
	requireRolledBackImportError(t, err, 3)
	rows, err := p.escStore.ListAllEscalationsLimited(t.Context(), 10)
	if err != nil || len(rows) != 0 {
		t.Fatalf("escalations survived rollback: %v %v", rows, err)
	}
	tasks, err := p.store.ListTasks(t.Context(), storage.TaskFilter{})
	if err != nil || len(tasks) != 0 {
		t.Fatalf("tasks survived rollback: %v %v", tasks, err)
	}
	digest, err := interchangeEnvelopeDigest(env)
	if err != nil {
		t.Fatal(err)
	}
	err = p.store.WithTx(t.Context(), func(tx storage.Store) error {
		entry, err := tx.(storage.InterchangeImportStore).GetInterchangeImport(t.Context(), digest)
		if err != nil {
			return err
		}
		if entry != nil {
			t.Fatalf("ledger survived rollback: %v", entry)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
