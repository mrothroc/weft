package embeddedstorage

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/reviewchain/reviewtest"

	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

type deployDeferralFixture struct {
	store                     *sqlite.SQLiteStore
	path, root, release, task string
	review                    *model.ReviewResult
	evidence                  releasecode.Evidence
	params                    []byte
}

func newDeployDeferralFixture(t *testing.T, findings int, criteria string) deployDeferralFixture {
	return deployDeferrals(t, findings, criteria, false)
}
func deployDeferrals(t *testing.T, findings int, criteria string, historical bool) deployDeferralFixture {
	t.Helper()
	withCleanGitCwd(t)
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	const file = "file.txt"
	body := []byte("committed content\n")
	if err := os.WriteFile(filepath.Join(root, file), body, 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", file}, {"commit", "-m", "review fixture"}, {"branch", "fixture-upstream"}, {"branch", "--set-upstream-to=fixture-upstream"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	dbRoot := t.TempDir()
	path := filepath.Join(dbRoot, "store.db")
	store, err := sqlite.New(path, dbRoot, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := t.Context()
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "project"})
	if err != nil {
		t.Fatal(err)
	}
	release, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: project.ID, Name: "release", Status: "in_progress", Labels: []string{"repo:" + filepath.Base(root)}})
	if err != nil {
		t.Fatal(err)
	}
	task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "follow-up", AcceptanceCriteria: criteria})
	if err != nil {
		t.Fatal(err)
	}
	head, err := releasecode.Head(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	e := releasecode.Evidence{
		Version: releasecode.Version1, Provider: releasecode.Provider{ID: "fixture", Source: "installed", Evaluator: "test", EvaluatorVersion: "1", PolicyVersion: "1"},
		ProjectID: project.ID, ReleaseID: release.ID, Root: root, Commit: head, Complete: true,
		Declared: []string{file}, Files: []releasecode.File{{Path: file, Bytes: int64(len(body)), SHA256: releasecode.Hash(body), ApplicableChecks: 1, CompletedChecks: 1}},
	}
	transport := NewEmbeddedTransport()
	if err := RegisterBuiltinStorage(transport, store); err != nil {
		t.Fatal(err)
	}
	var marker model.ReviewResult
	begin := sendStorage(t, transport, "begin_release_code_review", map[string]any{"entity": "review_results", "body": map[string]any{"evidence": e}})
	if err := json.Unmarshal(begin, &marker); err != nil {
		t.Fatal(err)
	}
	e = completeFromMarker(t, &marker, e)
	rawFindings := []json.RawMessage{json.RawMessage(`{"severity":"HIGH","category":"Code Quality","message":"First follow-up"}`)}
	if findings == 2 {
		rawFindings = append(rawFindings, json.RawMessage(`{"severity":"HIGH","category":"Testing","message":"Second follow-up"}`))
	}
	raw, err := json.Marshal(rawFindings)
	if err != nil {
		t.Fatal(err)
	}
	var row model.ReviewResult
	complete := sendStorage(t, transport, "complete_release_code_review", map[string]any{
		"entity": "review_results", "body": map[string]any{"evidence": e, "verdict": "needs_revision", "findings_json": string(raw)},
	})
	if err := json.Unmarshal(complete, &row); err != nil {
		t.Fatal(err)
	}
	prefix := ""
	if !historical {
		var items []releasecode.EvidenceFinding
		if err := json.Unmarshal(raw, &items); err != nil {
			t.Fatal(err)
		}
		for i := range items {
			items[i].File = file
		}
		result, attempt := reviewtest.Record(t, store, e, "example", "", items)
		row, e.AttemptID = *result, attempt
		if err := json.Unmarshal([]byte(row.FindingsJSON), &rawFindings); err != nil {
			t.Fatal(err)
		}
		prefix = "v2:static:" + attempt + ":"
	}
	deferrals := []map[string]string{}
	for i, item := range rawFindings {
		deferrals = append(deferrals, map[string]string{
			"finding": prefix + "v1:" + row.ID + ":" + strconv.Itoa(i+1) + ":" + releasecode.Hash(item),
			"task_id": task.ID, "named_test": "TestDeferredBehavior", "reason": "Track regression in the backlog",
		})
	}
	params, err := json.Marshal(map[string]any{"id": release.ID, "entity": "releases", "body": map[string]string{"status": "deployed"}, "operator": "operator", "code_review_deferrals": deferrals})
	if err != nil {
		t.Fatal(err)
	}
	return deployDeferralFixture{store: store, path: path, root: dbRoot, release: release.ID, task: task.ID, review: &row, evidence: e, params: params}
}

func TestDeployGate_PersistsAcceptedDeferral(t *testing.T) {
	f := newDeployDeferralFixture(t, 1, "Add TestDeferredBehavior.")
	if _, err := handleUpdateRelease(f.store)(fixtureReviewContext(t, "inactive-fixture"), f.params); err == nil || !strings.Contains(err.Error(), "active review:code owner") {
		t.Fatalf("inactive provider deferral was not refused: %v", err)
	}
	assertDeferralStoreAfterReopen(t, f, "in_progress", 0)
	if _, err := handleUpdateRelease(f.store)(fixtureReviewContext(t, f.evidence.ID), f.params); err != nil {
		t.Fatalf("deferral did not deploy: %v", err)
	}
	if _, err := handleUpdateRelease(f.store)(fixtureReviewContext(t, f.evidence.ID), f.params); err == nil || !strings.Contains(err.Error(), "current release status") {
		t.Fatalf("repeated deploy didn't refuse the current status: %v", err)
	}
	assertCommittedDeferral(t, f)
}

func TestDeployGate_BurndownDeferralEndToEnd(t *testing.T) {
	f := newDeployDeferralFixture(t, 1, "Add `TestDeferredBehavior` to cover the behavior.")
	transport := NewEmbeddedTransport()
	if err := RegisterBuiltinStorage(transport, f.store); err != nil {
		t.Fatal(err)
	}
	var request map[string]any
	if err := json.Unmarshal(f.params, &request); err != nil {
		t.Fatal(err)
	}
	operator := request["operator"]
	delete(request, "operator")
	delete(request, "code_review_deferrals")
	_, err := sendStorageRequest(t, transport, "update", request, fixtureReviewRuntimeContext(t, f.evidence.ID))
	if err == nil {
		t.Fatal("deployment without deferrals succeeded")
	}
	ref := regexp.MustCompile(`v2:static:[^ :]+:v1:[^ :]+:1:[a-f0-9]{64}`).FindString(err.Error())
	if ref == "" {
		t.Fatalf("gate refusal did not expose a finding reference: %v", err)
	}
	request["operator"] = operator
	request["code_review_deferrals"] = []map[string]string{{"finding": ref, "task_id": f.task, "named_test": "TestDeferredBehavior", "reason": "Track regression in the backlog"}}
	if _, err := sendStorageRequest(t, transport, "update", request, fixtureReviewRuntimeContext(t, f.evidence.ID)); err != nil {
		t.Fatal(err)
	}
	assertCommittedDeferral(t, f)
}

func assertCommittedDeferral(t *testing.T, f deployDeferralFixture) {
	t.Helper()
	assertDeferralStoreAfterReopen(t, f, "deployed", 1)
	var review, attempt, finding, task, namedTest, operator, reason, commit, recorded string
	err := f.store.DB().QueryRow(`SELECT review_result_id, review_attempt_id, finding_id, task_id, named_test, operator, reason, deploy_commit, recorded_at
		FROM release_code_review_deferrals WHERE release_id=?`, f.release).Scan(&review, &attempt, &finding, &task, &namedTest, &operator, &reason, &commit, &recorded)
	if err != nil {
		t.Fatal(err)
	}
	if review != f.review.ID || attempt != f.evidence.AttemptID || !strings.HasPrefix(finding, "v2:static:"+attempt+":v1:"+review+":1:") ||
		task != f.task || namedTest != "TestDeferredBehavior" || operator != "operator" || reason != "Track regression in the backlog" || commit != f.evidence.Commit {
		t.Fatalf("wrong deferral audit: %q", []string{review, attempt, finding, task, namedTest, operator, reason, commit})
	}
	if parsed, err := timefmt.Parse(recorded); err != nil || timefmt.Format(parsed) != recorded {
		t.Fatalf("invalid recorded_at %q: %v", recorded, err)
	}
}

func assertDeferralStoreAfterReopen(t *testing.T, f deployDeferralFixture, status string, count int) {
	t.Helper()
	reopened, err := sqlite.New(f.path, f.root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	row, err := reopened.GetRelease(t.Context(), f.release)
	if err != nil || row.Status != status {
		t.Fatalf("reopened release = %+v, %v, want %s", row, err, status)
	}
	var audits int
	if err := reopened.DB().QueryRow("SELECT COUNT(*) FROM release_code_review_deferrals").Scan(&audits); err != nil || audits != count {
		t.Fatalf("reopened audit count = %d, %v, want %d", audits, err, count)
	}
}

type deferralTaskReadFailure struct{ storage.Store }

func (s deferralTaskReadFailure) WithTx(ctx context.Context, fn func(storage.Store) error) error {
	return s.Store.WithTx(ctx, func(tx storage.Store) error { return fn(deferralTaskReadFailure{tx}) })
}
func (s deferralTaskReadFailure) GetTask(context.Context, string) (*model.Task, error) {
	return nil, errors.New("task store unavailable")
}

func TestDeployGate_DeferralFailuresAreAtomic(t *testing.T) {
	for _, tc := range []struct{ name, sql, remedy string }{
		{"task_lookup_error", "", "task store unavailable"},
		{"named_test_missing", "", "add the exact test name"},
		{"named_test_read_error", "", "could not read acceptance criteria"},
		{"findings_decode_error", "UPDATE review_results SET findings_json='{' WHERE verdict='needs_revision'", "findings are not a JSON array"},
		{"audit_insert_error", `CREATE TRIGGER refuse_second_deferral BEFORE INSERT ON release_code_review_deferrals
			WHEN (SELECT count(*) FROM release_code_review_deferrals) > 0
			BEGIN SELECT RAISE(ABORT, 'audit insert failed'); END`, "audit insert failed"},
		{"status_write_error", `CREATE TRIGGER refuse_deploy BEFORE UPDATE ON releases WHEN NEW.status='deployed'
			AND (SELECT count(*) FROM release_code_review_deferrals) = 2
			BEGIN SELECT RAISE(ABORT, 'status write failed after audits'); END`, "status write failed after audits"},
		{"commit_error", `CREATE TABLE deferral_test_parent (id INTEGER PRIMARY KEY);
			CREATE TABLE deferral_test_child (id INTEGER REFERENCES deferral_test_parent(id) DEFERRABLE INITIALLY DEFERRED);
			CREATE TRIGGER refuse_deferral_commit AFTER UPDATE ON releases WHEN NEW.status='deployed'
			BEGIN INSERT INTO deferral_test_child VALUES (1); END`, "committing transaction"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			criteria := "TestDeferredBehavior"
			switch tc.name {
			case "named_test_missing":
				criteria = "TestDeferredBehaviorExtra"
			case "named_test_read_error":
				criteria = string([]byte{0xff})
			}
			f := newDeployDeferralFixture(t, 2, criteria)
			if tc.sql != "" {
				if _, err := f.store.DB().Exec(tc.sql); err != nil {
					t.Fatalf("install refusal witness: %v", err)
				}
			}
			var store storage.Store = f.store
			if tc.name == "task_lookup_error" {
				store = deferralTaskReadFailure{store}
			}
			_, err := handleUpdateRelease(store)(fixtureReviewContext(t, f.evidence.ID), f.params)
			if err == nil || !strings.Contains(err.Error(), tc.remedy) {
				t.Errorf("expected %q refusal, got %v", tc.remedy, err)
			}
			if err := f.store.Close(); err != nil {
				t.Fatal(err)
			}
			assertDeferralStoreAfterReopen(t, f, "in_progress", 0)
		})
	}
}

func TestReleaseUpdate_DeferralIntentValidation(t *testing.T) {
	f := newDeployDeferralFixture(t, 1, "TestDeferredBehavior")
	for _, tc := range []struct{ name, patch, remedy string }{
		{"blank_operator", `{"operator":" "}`, "operator"},
		{"empty", `{"code_review_deferrals":[]}`, "nonempty"},
		{"null", `{"code_review_deferrals":null}`, "nonempty"},
		{"extra_field", `{"code_review_deferrals":[{"unexpected":"x"}]}`, "unexpected"},
		{"missing_link", `{"code_review_deferrals":[{"finding":"f","named_test":"TestName","reason":"tracked"}]}`, "link an open backlog task"},
		{"force", `{"force":true}`, "force"},
		{"skip", `{"allow_skip_code_review":true}`, "allow_skip_code_review"},
		{"bypass_reason", `{"bypass_reason":"emergency"}`, "bypass_reason"},
		{"same_status", `{"body":{"status":"in_progress"}}`, "in_progress to deployed"},
		{"missing_status", `{"body":{}}`, "in_progress to deployed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var request map[string]json.RawMessage
			if err := json.Unmarshal(f.params, &request); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tc.patch), &request); err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			_, err = handleUpdateRelease(f.store)(t.Context(), raw)
			var protocol *ProtocolError
			if !errors.As(err, &protocol) || protocol.Code != "INVALID_PARAMS" || !strings.Contains(protocol.Message, tc.remedy) {
				t.Fatalf("expected invalid params and %q, got %v", tc.remedy, err)
			}
		})
	}
}

type deferralSnapshotStore struct {
	storage.Store
	storage.ReleaseCodeDeferralAuditWriter
	storage.ReleaseReviewDecisionWriter
	afterTaskRead func() error
}

func (s deferralSnapshotStore) WithTx(ctx context.Context, fn func(storage.Store) error) error {
	return s.Store.WithTx(ctx, func(tx storage.Store) error {
		return fn(deferralSnapshotStore{Store: tx, ReleaseCodeDeferralAuditWriter: tx.(storage.ReleaseCodeDeferralAuditWriter), ReleaseReviewDecisionWriter: tx.(storage.ReleaseReviewDecisionWriter), afterTaskRead: s.afterTaskRead})
	})
}

func (s deferralSnapshotStore) GetTask(ctx context.Context, id string) (*model.Task, error) {
	task, err := s.Store.GetTask(ctx, id)
	if err == nil {
		err = s.afterTaskRead()
	}
	return task, err
}

// The deploy transaction holds the writer from its start, so its verdict is
// computed on one consistent state: a competing task or review write is
// refused busy while the transaction is open, never applied underneath it.
// A deploy that starts after such a change has committed sees the change.
func TestDeployGate_DeferralVerdictOnOneConsistentState(t *testing.T) {
	for _, change := range []string{"task", "review"} {
		t.Run(change, func(t *testing.T) {
			competing := func(t *testing.T, f deployDeferralFixture) func() error {
				t.Helper()
				other, err := sqlite.New(f.path, f.root, false)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = other.Close() })
				// Report a held writer at once instead of waiting it out.
				if _, err := other.DB().Exec("PRAGMA busy_timeout=0"); err != nil {
					t.Fatal(err)
				}
				return func() error {
					if change == "task" {
						_, err := other.DB().Exec(`UPDATE tasks SET status='cancelled' WHERE id=?`, f.task)
						return err
					}
					_, err := other.AdmitReleaseReviewAttempt(t.Context(), model.AdmitReleaseReviewAttempt{ProjectID: f.evidence.ProjectID, ReleaseID: f.release, Slot: "static", OwnerPluginID: f.evidence.ID, OwnerSource: f.evidence.Source, OwnerComponent: "example"})
					return err
				}
			}

			f := newDeployDeferralFixture(t, 1, "TestDeferredBehavior")
			write := competing(t, f)
			var during error
			attempts := 0
			store := deferralSnapshotStore{Store: f.store, afterTaskRead: func() error {
				attempts++
				during = write()
				return nil
			}}
			if _, err := handleUpdateRelease(store)(fixtureReviewContext(t, f.evidence.ID), f.params); err != nil {
				t.Fatalf("deploy on the state it read: %v (competing write: %v)", err, during)
			}
			if attempts == 0 {
				t.Fatal("the deploy transaction never read the task; the test proved nothing")
			}
			if during == nil || !strings.Contains(during.Error(), "database is locked") {
				t.Fatalf("the competing %s write must be refused busy while the deploy transaction is open, got %v", change, during)
			}
			assertCommittedDeferral(t, f)

			// The same change, committed before a deploy starts, is what that deploy sees.
			g := newDeployDeferralFixture(t, 1, "TestDeferredBehavior")
			if err := competing(t, g)(); err != nil {
				t.Fatalf("competing %s write with no deploy open: %v", change, err)
			}
			wantRemedy := "not finalized"
			if change == "task" {
				wantRemedy = "link an open backlog task"
			}
			_, err := handleUpdateRelease(g.store)(fixtureReviewContext(t, g.evidence.ID), g.params)
			if err == nil || !strings.Contains(err.Error(), wantRemedy) {
				t.Fatalf("deploy did not check the current %s: %v", change, err)
			}
			assertDeferralStoreAfterReopen(t, g, "in_progress", 0)
		})
	}
}
