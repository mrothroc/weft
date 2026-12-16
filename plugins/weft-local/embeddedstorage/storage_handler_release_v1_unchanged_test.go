package embeddedstorage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	coregate "wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/transition"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
)

// v1DeployOutcome is the observable result of driving one version 1 deploy
// scenario through one update path. The gate set, audit rows and error mapping
// are captured so the current code can be compared with the e899d4726 baseline.
type v1DeployOutcome struct {
	Deployed bool     `json:"deployed"`
	Gates    []string `json:"gates"`
	// TransactionWraps distinguishes the unchanged version 1 path (no
	// transaction) from a deploy wrongly rerouted through the atomic writer
	// (one transaction). It makes this test sensitive to the rejected reroute.
	TransactionWraps int      `json:"transaction_wraps"`
	DecisionRows     int      `json:"decision_rows"`
	AuditRows        int      `json:"audit_rows"`
	AuditFindings    []string `json:"audit_findings,omitempty"`
	ErrorCode        string   `json:"error_code,omitempty"`
	ErrorMarkers     []string `json:"error_markers,omitempty"`
}

// countingStore forwards every store method but counts WithTx calls and keeps
// the optional ports the deploy gate and routing need. The transaction callback
// still receives the real transaction store, so the atomic writer's own port
// assertions are unchanged.
type countingStore struct {
	storage.Store
	transactions int
}

func (s *countingStore) WithTx(ctx context.Context, fn func(storage.Store) error) error {
	s.transactions++
	return s.Store.WithTx(ctx, fn)
}

// v1AttemptsReader mirrors the attempts-read port structurally, so this helper
// file keeps compiling against the e899d4726 baseline where the named storage
// interface did not yet exist.
type v1AttemptsReader interface {
	LatestReleaseReviewAttempts(ctx context.Context, releaseID string) ([]model.ReleaseReviewAttempt, error)
}

func (s *countingStore) LatestReleaseReviewAttempts(ctx context.Context, releaseID string) ([]model.ReleaseReviewAttempt, error) {
	reader, ok := s.Store.(v1AttemptsReader)
	if !ok {
		return nil, errors.New("release review attempts unavailable")
	}
	return reader.LatestReleaseReviewAttempts(ctx, releaseID)
}

func (s *countingStore) GetTaskDesignCompletion(ctx context.Context, taskID string) (*taskaudit.DesignApproval, error) {
	reader, ok := s.Store.(storage.TaskDesignCompletionReader)
	if !ok {
		return nil, nil
	}
	return reader.GetTaskDesignCompletion(ctx, taskID)
}

var (
	_ v1AttemptsReader                   = (*countingStore)(nil)
	_ storage.TaskDesignCompletionReader = (*countingStore)(nil)
)

const v1DeployGoldenFile = "v1_deploy_unchanged.json"

// v1TestdataDir locates the committed fixture directory from the test source
// file, because the scenario fixtures call t.Chdir into their git worktrees and
// the process working directory is no longer the package directory.
func v1TestdataDir(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the test source file")
	}
	return filepath.Join(filepath.Dir(file), "testdata")
}

// recordReleaseGateSet wraps the package gate registry so a scenario can report
// exactly which transition gates it ran, then restores the registry at cleanup.
func recordReleaseGateSet(t *testing.T) *[]string {
	t.Helper()
	original := releaseTransitionGates
	ran := []string{}
	wrapped := make(map[string]transition.GateFunc, len(original))
	for name, fn := range original {
		name, fn := name, fn
		wrapped[name] = func(ctx context.Context, evidence coregate.StageOutput) (coregate.GateResult, error) {
			ran = append(ran, name)
			return fn(ctx, evidence)
		}
	}
	releaseTransitionGates = wrapped
	t.Cleanup(func() { releaseTransitionGates = original })
	return &ran
}

func v1StoreDB(t *testing.T, store storage.Store) *sql.DB {
	t.Helper()
	handle, ok := store.(interface{ DB() *sql.DB })
	if !ok {
		t.Fatalf("store %T does not expose DB()", store)
	}
	return handle.DB()
}

func v1Count(t *testing.T, store storage.Store, query string, args ...any) int {
	t.Helper()
	var count int
	if err := v1StoreDB(t, store).QueryRow(query, args...).Scan(&count); err != nil {
		t.Fatalf("count query %q: %v", query, err)
	}
	return count
}

func v1AuditFindings(t *testing.T, store storage.Store, releaseID string) []string {
	t.Helper()
	rows, err := v1StoreDB(t, store).Query(`SELECT finding_id FROM release_code_review_deferrals WHERE release_id=? ORDER BY finding_id`, releaseID)
	if err != nil {
		t.Fatalf("audit findings query: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var finding string
		if err := rows.Scan(&finding); err != nil {
			t.Fatal(err)
		}
		// finding is v1:<review_result_id>:<index>:<hash>. The review result
		// id is allocated per fixture, so retain only the stable tail.
		parts := strings.Split(finding, ":")
		if len(parts) >= 3 {
			out = append(out, strings.Join(parts[len(parts)-2:], ":"))
		} else {
			out = append(out, finding)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func v1ProtocolCode(err error) string {
	var pe *ProtocolError
	if errors.As(err, &pe) {
		return pe.Code
	}
	if err == nil {
		return ""
	}
	return "OTHER"
}

func v1ErrorMarkers(err error) []string {
	if err == nil {
		return nil
	}
	var markers []string
	for _, marker := range []string{"release_shipped", "code_review", "no release-scoped code review", "needs_revision", "release_review_required"} {
		if strings.Contains(err.Error(), marker) {
			markers = append(markers, marker)
		}
	}
	if strings.Contains(err.Error(), "local:release_shipped") {
		markers = append(markers, "source:local:release_shipped")
	}
	return markers
}

func v1Observe(t *testing.T, store storage.Store, releaseID string, ran *[]string, err error) v1DeployOutcome {
	t.Helper()
	release, getErr := store.GetRelease(context.Background(), releaseID)
	if getErr != nil {
		t.Fatalf("read release after deploy: %v", getErr)
	}
	gates := append([]string(nil), (*ran)...)
	sort.Strings(gates)
	return v1DeployOutcome{
		Deployed:      release.Status == string(model.ReleaseStatusDeployed),
		Gates:         gates,
		DecisionRows:  v1Count(t, store, `SELECT COUNT(*) FROM release_review_decisions WHERE release_id=?`, releaseID),
		AuditRows:     v1Count(t, store, `SELECT COUNT(*) FROM release_code_review_deferrals WHERE release_id=?`, releaseID),
		AuditFindings: v1AuditFindings(t, store, releaseID),
		ErrorCode:     v1ProtocolCode(err),
		ErrorMarkers:  v1ErrorMarkers(err),
	}
}

// v1ApprovedFixture creates a completed in_progress release with an approved
// version 1 release-scoped review and returns the store and release id.
func v1ApprovedFixture(t *testing.T) (storage.Store, string) {
	t.Helper()
	transport, store, projectID := newTestTransport(t)
	withCleanPushedGitCwd(t)
	releaseID := createReleaseWithCompletedTasksForGate(t, transport, store, projectID, "v1-approved")
	recordHistoricalApproval(t, store, releaseID, "")
	return store, releaseID
}

// v1RefusedFixture creates a completed in_progress release with no review.
func v1RefusedFixture(t *testing.T) (storage.Store, string) {
	t.Helper()
	transport, store, projectID := newTestTransport(t)
	withCleanPushedGitCwd(t)
	releaseID := createReleaseWithCompletedTasksForGate(t, transport, store, projectID, "v1-refused")
	return store, releaseID
}

func v1DeployParams(t *testing.T, releaseID string) []byte {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"id": releaseID, "entity": "releases", "body": map[string]string{"status": "deployed"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// v1RunHandler drives one scenario through handleUpdateRelease.
func v1RunHandler(t *testing.T, store storage.Store, releaseID string, params []byte, provider string) v1DeployOutcome {
	t.Helper()
	ran := recordReleaseGateSet(t)
	wrapped := &countingStore{Store: store}
	_, err := handleUpdateRelease(wrapped)(fixtureReviewContext(t, provider), params)
	out := v1Observe(t, store, releaseID, ran, err)
	out.TransactionWraps = wrapped.transactions
	return out
}

// v1RunService drives one scenario through ReleaseService.Update with the same
// gate and atomic writer the production bridge wires.
func v1RunService(t *testing.T, store storage.Store, releaseID string, intent service.ReleaseTransitionIntent, provider string) v1DeployOutcome {
	t.Helper()
	ran := recordReleaseGateSet(t)
	wrapped := &countingStore{Store: store}
	svc := service.NewReleaseService(wrapped)
	svc.SetTransitionGate(func(ctx context.Context, id, from, to string, in service.ReleaseTransitionIntent) error {
		return RunReleaseTransitionGate(ctx, wrapped, id, from, to, in)
	})
	svc.SetDeferralUpdate(func(ctx context.Context, id string, update model.UpdateRelease, in service.ReleaseTransitionIntent) (*model.Release, error) {
		return UpdateReleaseWithDeferrals(ctx, wrapped, id, update, in)
	})
	deployed := string(model.ReleaseStatusDeployed)
	_, err := svc.Update(fixtureReviewContext(t, provider), releaseID,
		model.UpdateRelease{Status: &deployed}, service.WithTransitionIntent(intent))
	out := v1Observe(t, store, releaseID, ran, err)
	out.TransactionWraps = wrapped.transactions
	return out
}

func v1DeferralIntent(t *testing.T, params []byte) service.ReleaseTransitionIntent {
	t.Helper()
	var raw struct {
		Operator            string                 `json:"operator"`
		CodeReviewDeferrals []releasecode.Deferral `json:"code_review_deferrals"`
	}
	if err := json.Unmarshal(params, &raw); err != nil {
		t.Fatal(err)
	}
	return service.ReleaseTransitionIntent{Operator: raw.Operator, Deferrals: raw.CodeReviewDeferrals}
}

// TestV1DeployTransitionPathUnchanged pins the version 1 deploy behaviour
// against a fixture captured from e899d4726. A release with NO attempt rows
// must refuse historical evidence in both handleUpdateRelease and
// ReleaseService.Update: the same transition gates run, the same audit rows
// commit, the same error maps out, and no release review decision row is ever
// written. Drive the capture with WEFT_CAPTURE_V1_DEPLOY=<dir>.
func TestV1DeployTransitionPathUnchanged(t *testing.T) {
	got := map[string]v1DeployOutcome{}

	// APPROVED: a historical approval now requires re-review.
	func() {
		store, releaseID := v1ApprovedFixture(t)
		got["approved/handler"] = v1RunHandler(t, store, releaseID, v1DeployParams(t, releaseID), "fixture-provider")
	}()
	func() {
		store, releaseID := v1ApprovedFixture(t)
		got["approved/service"] = v1RunService(t, store, releaseID, service.ReleaseTransitionIntent{}, "fixture-provider")
	}()

	// REFUSED: a completed release with no release-scoped review is refused.
	func() {
		store, releaseID := v1RefusedFixture(t)
		got["refused/handler"] = v1RunHandler(t, store, releaseID, v1DeployParams(t, releaseID), "fixture-provider")
	}()
	func() {
		store, releaseID := v1RefusedFixture(t)
		got["refused/service"] = v1RunService(t, store, releaseID, service.ReleaseTransitionIntent{}, "fixture-provider")
	}()

	// DEFERRAL: a needs_revision HIGH finding covered by an audited deferral.
	func() {
		f := deployDeferrals(t, 1, "Add `TestDeferredBehavior` to cover the behavior.", true)
		got["deferral/handler"] = v1RunHandler(t, f.store, f.release, f.params, f.evidence.ID)
	}()
	func() {
		f := deployDeferrals(t, 1, "Add `TestDeferredBehavior` to cover the behavior.", true)
		got["deferral/service"] = v1RunService(t, f.store, f.release, v1DeferralIntent(t, f.params), f.evidence.ID)
	}()

	if dir := os.Getenv("WEFT_CAPTURE_V1_DEPLOY"); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil { // #nosec G703 -- test-only capture dir from WEFT_CAPTURE_V1_DEPLOY
			t.Fatal(err)
		}
		data, err := json.MarshalIndent(got, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, v1DeployGoldenFile), append(data, '\n'), 0o644); err != nil { // #nosec G703 -- test-only capture path
			t.Fatal(err)
		}
		return
	}

	data, err := os.ReadFile(filepath.Join(v1TestdataDir(t), v1DeployGoldenFile))
	if err != nil {
		t.Fatalf("read golden %s: %v", v1DeployGoldenFile, err)
	}
	var want map[string]v1DeployOutcome
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatalf("decode golden %s: %v", v1DeployGoldenFile, err)
	}
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(want)
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("version 1 deploy behaviour changed\n got: %s\nwant: %s", gotJSON, wantJSON)
	}
}
