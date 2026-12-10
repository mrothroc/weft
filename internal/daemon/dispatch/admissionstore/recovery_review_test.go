package admissionstore

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestRecoveryInspectAndPlanBindAttemptLedger(t *testing.T) {
	s, r := journalFixture(t)
	first := journalBegin(t, s, r, "ledger")
	if _, e := s.FinishSubmission(t.Context(), r, first.Token, "unknown"); e != nil {
		t.Fatal(e)
	}
	sel := RecoverySelector{Key: r.Key, RunID: r.Run.RunID}
	before, e := s.InspectRecovery(t.Context(), sel, "operator")
	if e != nil {
		t.Fatal(e)
	}
	second := journalBegin(t, s, r, "ledger")
	after, e := s.InspectRecovery(t.Context(), sel, "operator")
	if e != nil {
		t.Fatal(e)
	}
	if before.Plan == after.Plan {
		t.Fatal("new in-flight invocation omitted from recovery plan")
	}
	raw, e := json.Marshal(after)
	if e != nil {
		t.Fatal(e)
	}
	var decoded struct {
		Attempts []struct {
			Token   string `json:"token"`
			Digest  string `json:"request_digest"`
			Outcome string `json:"outcome"`
		} `json:"attempts"`
	}
	if e = json.Unmarshal(raw, &decoded); e != nil {
		t.Fatal(e)
	}
	if len(decoded.Attempts) != 2 {
		t.Fatalf("missing attempt snapshot: %s", raw)
	}
	tokens := []string{first.Token, second.Token}
	sort.Strings(tokens)
	for i, attempt := range decoded.Attempts {
		if attempt.Token != tokens[i] || attempt.Digest == "" {
			t.Fatalf("unordered/incomplete attempts: %s", raw)
		}
		want := "pending"
		if attempt.Token == first.Token {
			want = "unknown"
		}
		if attempt.Outcome != want {
			t.Fatalf("wrong attempt outcome: %s", raw)
		}
	}
	var audited map[string]json.RawMessage
	if e = json.Unmarshal(after.Audit[len(after.Audit)-1].Displayed, &audited); e != nil {
		t.Fatal(e)
	}
	// Displayed facts use the same typed snapshot as the inspection response.
	if len(audited["Attempts"]) == 0 && len(audited["attempts"]) == 0 {
		t.Fatal("audit omitted invocation ledger")
	}
	var auditFacts struct {
		Attempts []struct {
			Token   string `json:"token"`
			Digest  string `json:"request_digest"`
			Outcome string `json:"outcome"`
		}
	}
	if e = json.Unmarshal(after.Audit[len(after.Audit)-1].Displayed, &auditFacts); e != nil {
		t.Fatal(e)
	}
	if !reflect.DeepEqual(auditFacts.Attempts, decoded.Attempts) {
		t.Fatal("audit did not freeze exact attempt snapshot")
	}
	again, e := s.InspectRecovery(t.Context(), sel, "operator")
	if e != nil || again.Plan != after.Plan {
		t.Fatal("inspect-only audit changed the plan", e)
	}
}
func TestRecoveryUnknownRunReturnsNotFound(t *testing.T) {
	s, r := journalFixture(t)
	_, e := s.InspectRecovery(t.Context(), RecoverySelector{Key: r.Key, RunID: "missing"}, "operator")
	if !errors.Is(e, ErrNotFound) {
		t.Fatalf("unknown run conflated with conflict: %v", e)
	}
}

func TestRecoveryRedactsProviderOptions(t *testing.T) {
	s, r := journalFixture(t)
	ctx := t.Context()
	const submitted = `{"contract":{"workspace_sha256":"checksum","provider_options":{"private-key":"private-value"}}}`
	const frozen = `{"Request":` + submitted + `}`
	attempt := journalBegin(t, s, r, "ledger")
	db, err := s.open(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(ctx, "UPDATE dispatch_admissions SET frozen_request=? WHERE run_id=?", []byte(frozen), r.Run.RunID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE dispatch_enqueue_submissions SET request=? WHERE run_id=?", []byte(submitted), r.Run.RunID); err != nil {
		t.Fatal(err)
	}

	r.FrozenRequest = []byte(frozen)
	legacy, err := json.Marshal(struct {
		Record     Record
		Submission Submission
	}{r, Submission{Request: []byte(submitted)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO dispatch_admission_recoveries VALUES(?,?,?,?,?,?,?)", "legacy-event", r.Run.RunID, "operator", "inspect", "2020-01-01", legacy, []byte("null")); err != nil {
		t.Fatal(err)
	}
	sel := RecoverySelector{Key: r.Key, RunID: r.Run.RunID}
	view, err := s.InspectRecovery(ctx, sel, "operator")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	var output RecoveryView
	if err = json.Unmarshal(raw, &output); err != nil {
		t.Fatal(err)
	}
	assertRedacted := func(label string, record Record, submission Submission) {
		t.Helper()
		for _, body := range [][]byte{record.FrozenRequest, submission.Request} {
			if strings.Contains(string(body), "private-") || strings.Contains(string(body), "provider_options") {
				t.Errorf("%s exposed private options", label)
			}
			if !strings.Contains(string(body), "checksum") {
				t.Errorf("%s dropped the checksum", label)
			}
		}
	}
	assertDisplay := func(label string, display json.RawMessage) {
		t.Helper()
		var decoded struct {
			Record     Record
			Submission Submission
		}
		if err := json.Unmarshal(display, &decoded); err != nil {
			t.Fatal(err)
		}
		assertRedacted(label, decoded.Record, decoded.Submission)
	}
	assertRedacted("recovery view", view.Record, view.Submission)
	assertRedacted("recovery JSON", output.Record, output.Submission)
	assertDisplay("current display", output.Displayed)
	for _, event := range output.Audit {
		assertDisplay(event.ID, event.Displayed)
	}
	if len(output.Audit) != 2 || !bytes.Equal(output.Audit[1].Displayed, output.Displayed) || len(output.Attempts) != 1 || output.Attempts[0].Token != attempt.Token {
		t.Fatal("recovery output lost audit or invocation facts")
	}
	persisted, err := s.ReadSubmission(ctx, r)
	if err != nil || string(persisted.Request) != submitted {
		t.Fatal("display projection altered replay bytes")
	}
	var latest []byte
	if err := db.QueryRowContext(ctx, "SELECT displayed FROM dispatch_admission_recoveries WHERE event_id=?", output.Audit[1].ID).Scan(&latest); err != nil {
		t.Fatal(err)
	}
	assertDisplay("persisted audit", latest)
}

func TestRecoveryFenceBindsHiddenSubmissionOptions(t *testing.T) {
	s, r := journalFixture(t)
	ctx := t.Context()
	journalBegin(t, s, r, "ledger")
	db, err := s.open(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	writeValue := func(value string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, "UPDATE dispatch_enqueue_submissions SET request=? WHERE run_id=?", []byte(`{"contract":{"provider_options":{"key":"`+value+`"}}}`), r.Run.RunID); err != nil {
			t.Fatal(err)
		}
	}
	sel := RecoverySelector{Key: r.Key, RunID: r.Run.RunID}
	writeValue("first")
	before, err := s.recoverySnapshot(ctx, sel)
	if err != nil {
		t.Fatal(err)
	}
	writeValue("second")
	after, err := s.recoverySnapshot(ctx, sel)
	if err != nil {
		t.Fatal(err)
	}
	if before.Plan != after.Plan || !bytes.Equal(before.Displayed, after.Displayed) {
		t.Fatal("hidden option change reached recovery display or plan")
	}
	if sameRecoverySnapshot(&before, &after) {
		t.Fatal("hidden option change bypassed stale snapshot fencing")
	}
}
