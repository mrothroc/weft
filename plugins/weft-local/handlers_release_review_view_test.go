package weftlocal_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// releaseReviewGetFixture builds a store and plugin without a git checkout: the
// releases get handler is a pure store read, and only the review evidence
// helpers touch the review tables.
func releaseReviewGetFixture(t *testing.T) (*weftlocal.Plugin, *sqlite.SQLiteStore, string, string) {
	t.Helper()
	root := t.TempDir()
	store, err := sqlite.New(filepath.Join(t.TempDir(), "sdlc.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	release, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: project.ID, Name: "release", Status: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p, store, project.ID, release.ID
}

// releaseReviewGetFixtureWithStore builds the same stored release and plugin as
// releaseReviewGetFixture, but lets the caller wrap the store. A nil wrap keeps
// the raw SQLite store.
func releaseReviewGetFixtureWithStore(t *testing.T, wrap func(storage.Store) storage.Store) (*weftlocal.Plugin, string) {
	t.Helper()
	root := t.TempDir()
	store, err := sqlite.New(filepath.Join(t.TempDir(), "sdlc.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	release, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: project.ID, Name: "release", Status: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	var selected storage.Store = store
	if wrap != nil {
		selected = wrap(store)
	}
	p, err := weftlocal.New("", weftlocal.WithStore(selected), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p, release.ID
}

// storeWithUnavailableAttemptRead reports the required read as unavailable,
// which the view renders as an explicit unavailable section.
type storeWithUnavailableAttemptRead struct{ storage.Store }

func (storeWithUnavailableAttemptRead) LatestReleaseReviewAttempts(context.Context, string) ([]model.ReleaseReviewAttempt, error) {
	return nil, model.ErrServiceUnavailable
}

// storeWithFailingAttemptRead returns a genuine read error, which must fail the
// get rather than masquerade as an empty or unavailable section.
type storeWithFailingAttemptRead struct{ storage.Store }

func (storeWithFailingAttemptRead) LatestReleaseReviewAttempts(context.Context, string) ([]model.ReleaseReviewAttempt, error) {
	return nil, errors.New("attempt read exploded")
}

func releasesGetRaw(t *testing.T, p *weftlocal.Plugin, releaseID string) json.RawMessage {
	t.Helper()
	args, err := json.Marshal(map[string]any{"action": "get", "release_id": releaseID})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := p.HandleRequest(context.Background(), "releases", args)
	if err != nil {
		t.Fatalf("releases get: %v", err)
	}
	return raw
}

// releasesGetView decodes the additive code_review object plus the existing
// task_scores for shape assertions.
type releasesGetView struct {
	CodeReview struct {
		Version2Available bool   `json:"version2_available"`
		Version2Reason    string `json:"version2_reason"`
		Version2          []struct {
			EvidenceVersion   int            `json:"evidence_version"`
			Slot              string         `json:"slot"`
			ReviewerID        string         `json:"reviewer_id"`
			ReviewerKind      string         `json:"reviewer_kind"`
			Model             string         `json:"model"`
			TrustKind         string         `json:"trust_kind"`
			Disposition       string         `json:"disposition"`
			Reason            string         `json:"reason"`
			Complete          bool           `json:"complete"`
			FindingsTotal     int            `json:"findings_total"`
			FindingsTruncated bool           `json:"findings_truncated"`
			SeverityCounts    map[string]int `json:"severity_counts"`
			Findings          []struct {
				Severity       string `json:"severity"`
				File           string `json:"file"`
				Message        string `json:"message"`
				Recommendation string `json:"recommendation"`
				Ref            string `json:"ref"`
				TextTruncated  bool   `json:"text_truncated"`
			} `json:"findings"`
		} `json:"version2"`
		Version1Available bool   `json:"version1_available"`
		Version1Reason    string `json:"version1_reason"`
		Version1          struct {
			EvidenceVersion   int `json:"evidence_version"`
			Present           bool
			Verdict           string         `json:"verdict"`
			FindingsTotal     int            `json:"findings_total"`
			FindingsTruncated bool           `json:"findings_truncated"`
			SeverityCounts    map[string]int `json:"severity_counts"`
			Findings          []struct {
				Severity      string `json:"severity"`
				Message       string `json:"message"`
				Ref           string `json:"ref"`
				TextTruncated bool   `json:"text_truncated"`
			} `json:"findings"`
		} `json:"version1"`
	} `json:"code_review"`
	TaskScores json.RawMessage `json:"task_scores"`
}

func decodeReleasesGetView(t *testing.T, raw json.RawMessage) releasesGetView {
	t.Helper()
	var got releasesGetView
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal releases get: %v\n%s", err, raw)
	}
	return got
}

func v2Evidence(releaseID, reviewerID, kind, model, trust, disposition string, findings []releasecode.EvidenceFinding) releasecode.EvidenceV2 {
	return releasecode.EvidenceV2{
		Version:      releasecode.Version2,
		ReviewerID:   reviewerID,
		ReviewerKind: kind,
		Model:        model,
		TrustKind:    trust,
		Summary:      "reviewed",
		Disposition:  disposition,
		Complete:     true,
		Findings:     findings,
	}
}

// finalizeV2 admits, binds and finalizes one Version 2 attempt for a slot.
func finalizeV2(t *testing.T, store *sqlite.SQLiteStore, projectID, releaseID, slot string, evidence releasecode.EvidenceV2) *model.ReviewResult {
	t.Helper()
	ctx := context.Background()
	attempt, err := store.AdmitReleaseReviewAttempt(ctx, model.AdmitReleaseReviewAttempt{
		ProjectID: projectID, ReleaseID: releaseID, Slot: slot,
		OwnerPluginID: "weft-local", OwnerSource: "bundled", OwnerComponent: "gates",
		AdapterVersion: "1", ConfigSHA256: strings.Repeat("a", 64), PolicySHA256: strings.Repeat("b", 64),
	})
	if err != nil {
		t.Fatalf("admit %s: %v", slot, err)
	}
	request := []byte(`{"review":"` + releaseID + `"}`)
	sum := sha256.Sum256(request)
	digest := hex.EncodeToString(sum[:])
	if _, err := store.BindReleaseReviewAttemptScope(ctx, attempt.AttemptID, request, digest); err != nil {
		t.Fatalf("bind %s: %v", slot, err)
	}
	evidence.AttemptID = attempt.AttemptID
	evidence.Slot = slot
	evidence.ProjectID = projectID
	evidence.ReleaseID = releaseID
	evidence.RequestSHA256 = digest
	evidence.PolicySHA256 = strings.Repeat("b", 64)
	evidence.Owner = releasecode.Tuple{PluginID: "weft-local", DiscoverySource: "bundled", Component: "gates"}
	evidence.Provider = evidence.Owner
	evidence.Adapter = releasecode.Adapter{Version: "1", ConfigSHA256: strings.Repeat("a", 64)}
	if evidence.TrustKind == "deterministic" {
		evidence.Model = ""
		evidence.Coverage = releasecode.Coverage{Structural: true, Applicable: 1, Completed: 1}
	}
	evidence.Normalize()
	findingsJSON, err := json.Marshal(evidence.Findings)
	if err != nil {
		t.Fatal(err)
	}
	evidenceJSON, err := json.Marshal(evidence)
	if err != nil {
		t.Fatal(err)
	}
	result, err := store.FinalizeReleaseReviewAttempt(ctx, model.FinalizeReleaseReviewAttempt{
		AttemptID: attempt.AttemptID, Verdict: evidence.Disposition,
		FindingsJSON: string(findingsJSON), EvidenceJSON: string(evidenceJSON),
	})
	if err != nil {
		t.Fatalf("finalize %s: %v", slot, err)
	}
	return result
}

func TestReleasesGetRendersV2ReviewerRows(t *testing.T) {
	p, store, project, release := releaseReviewGetFixture(t)
	finalizeV2(t, store, project, release, "static", v2Evidence(release, "static-reviewer", "agent", "static-model", "deterministic", releasecode.DispositionStructural, []releasecode.EvidenceFinding{
		{Severity: "HIGH", File: "a.go", Message: "blocking issue", Category: "correctness", Line: 4},
	}))
	finalizeV2(t, store, project, release, "attest", v2Evidence(release, "human-reviewer", "human", "gpt", "human", releasecode.DispositionNeedsRevision, []releasecode.EvidenceFinding{
		{Severity: "MEDIUM", File: "b.go", Message: "minor issue", Category: "style", Recommendation: "tidy"},
	}))

	got := decodeReleasesGetView(t, releasesGetRaw(t, p, release)).CodeReview
	if len(got.Version2) != 2 {
		t.Fatalf("version2 entries = %d, want 2: %+v", len(got.Version2), got.Version2)
	}
	// Ordered by slot: attest before static.
	attest, static := got.Version2[0], got.Version2[1]
	if attest.Slot != "attest" || static.Slot != "static" {
		t.Fatalf("version2 order = %q,%q", attest.Slot, static.Slot)
	}
	if attest.EvidenceVersion != 2 || static.EvidenceVersion != 2 {
		t.Fatalf("evidence_version not 2: %+v", got.Version2)
	}
	if attest.ReviewerID != "human-reviewer" || attest.ReviewerKind != "human" || attest.Model != "gpt" || attest.TrustKind != "human" {
		t.Fatalf("attest identity = %+v", attest)
	}
	if !attest.Complete || attest.Disposition != releasecode.DispositionNeedsRevision {
		t.Fatalf("attest verdict = %+v", attest)
	}
	if static.ReviewerID != "static-reviewer" || static.ReviewerKind != "agent" || static.TrustKind != "deterministic" {
		t.Fatalf("static identity = %+v", static)
	}
	if static.Disposition != releasecode.DispositionStructural {
		t.Fatalf("static disposition = %q", static.Disposition)
	}
	if len(static.Findings) != 1 {
		t.Fatalf("static findings = %+v", static.Findings)
	}
	if !strings.HasPrefix(static.Findings[0].Ref, "v2:static:") {
		t.Fatalf("finding ref = %q, want v2:static:<attempt>:...", static.Findings[0].Ref)
	}
	if static.SeverityCounts["HIGH"] != 1 || attest.SeverityCounts["MEDIUM"] != 1 {
		t.Fatalf("severity counts = %+v / %+v", static.SeverityCounts, attest.SeverityCounts)
	}
}

func TestReleasesGetRendersV1EvidenceWithVersion(t *testing.T) {
	p, store, _, release := releaseReviewGetFixture(t)
	evidenceJSON, err := json.Marshal(releasecode.Evidence{Version: 1, Reason: "complete evaluation"})
	if err != nil {
		t.Fatal(err)
	}
	findingsJSON, err := json.Marshal([]review.Finding{
		{Severity: "HIGH", Category: "correctness", File: "a.go", Line: 3, Message: "blocking"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateReviewResult(context.Background(), model.CreateReviewResult{
		ReleaseID: release, ReviewType: model.ReviewTypeCode,
		Verdict: model.ReviewVerdictNeedsRevision, EvidenceJSON: string(evidenceJSON), FindingsJSON: string(findingsJSON),
	}); err != nil {
		t.Fatal(err)
	}

	raw := releasesGetRaw(t, p, release)
	got := decodeReleasesGetView(t, raw).CodeReview
	if !got.Version1.Present {
		t.Fatalf("version1 not present: %+v", got.Version1)
	}
	if got.Version1.EvidenceVersion != 1 {
		t.Fatalf("version1 evidence_version = %d, want 1", got.Version1.EvidenceVersion)
	}
	if got.Version1.Verdict != model.ReviewVerdictNeedsRevision {
		t.Fatalf("version1 verdict = %q", got.Version1.Verdict)
	}
	if len(got.Version1.Findings) != 1 || !strings.HasPrefix(got.Version1.Findings[0].Ref, "v1:") {
		t.Fatalf("version1 findings = %+v", got.Version1.Findings)
	}
	lower := strings.ToLower(string(raw))
	if !strings.Contains(lower, `"historical":true`) {
		t.Fatalf("version 1 evidence was not labelled historical: %s", raw)
	}
}

func TestReleasesGetBoundsFindings(t *testing.T) {
	p, store, _, release := releaseReviewGetFixture(t)
	findings := make([]review.Finding, 0, 25)
	findings = append(findings, review.Finding{Severity: "HIGH", Category: "correctness", File: "long.go", Message: strings.Repeat("x", 5000)})
	for i := 1; i < 25; i++ {
		findings = append(findings, review.Finding{Severity: "LOW", Category: "style", File: "f.go", Message: "small"})
	}
	evidenceJSON, err := json.Marshal(releasecode.Evidence{Version: 1, Reason: "complete evaluation"})
	if err != nil {
		t.Fatal(err)
	}
	findingsJSON, err := json.Marshal(findings)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateReviewResult(context.Background(), model.CreateReviewResult{
		ReleaseID: release, ReviewType: model.ReviewTypeCode,
		Verdict: model.ReviewVerdictNeedsRevision, EvidenceJSON: string(evidenceJSON), FindingsJSON: string(findingsJSON),
	}); err != nil {
		t.Fatal(err)
	}

	got := decodeReleasesGetView(t, releasesGetRaw(t, p, release)).CodeReview
	if got.Version1.FindingsTotal != 25 {
		t.Fatalf("findings_total = %d, want 25", got.Version1.FindingsTotal)
	}
	if !got.Version1.FindingsTruncated {
		t.Fatalf("findings_truncated = false, want true")
	}
	if len(got.Version1.Findings) != 20 {
		t.Fatalf("rendered findings = %d, want cap 20", len(got.Version1.Findings))
	}
	if got.Version1.SeverityCounts["HIGH"]+got.Version1.SeverityCounts["LOW"] != 25 {
		t.Fatalf("severity summary = %+v, want 25 total", got.Version1.SeverityCounts)
	}
	if len(got.Version1.Findings[0].Message) > 2048 {
		t.Fatalf("finding message not bounded: %d bytes", len(got.Version1.Findings[0].Message))
	}
	if !got.Version1.Findings[0].TextTruncated {
		t.Fatalf("long finding did not report a text bound")
	}
}

func TestReleasesGetNoReviewRowsRendersEmptyState(t *testing.T) {
	p, _, _, release := releaseReviewGetFixture(t)
	view := decodeReleasesGetView(t, releasesGetRaw(t, p, release))
	got := view.CodeReview
	if len(got.Version2) != 0 {
		t.Fatalf("version2 = %+v, want empty", got.Version2)
	}
	if !got.Version2Available || got.Version2Reason != "" {
		t.Fatalf("version2 available=%v reason=%q, want available with no reason", got.Version2Available, got.Version2Reason)
	}
	if !got.Version1Available || got.Version1Reason != "" {
		t.Fatalf("version1 available=%v reason=%q, want available with no reason", got.Version1Available, got.Version1Reason)
	}
	if got.Version1.Present {
		t.Fatalf("version1 present = true with no rows: %+v", got.Version1)
	}
	if got.Version1.EvidenceVersion != 1 {
		t.Fatalf("version1 evidence_version = %d, want 1", got.Version1.EvidenceVersion)
	}
	if got.Version1.FindingsTotal != 0 || got.Version1.FindingsTruncated {
		t.Fatalf("version1 not empty: %+v", got.Version1)
	}
	if string(view.TaskScores) != "[]" {
		t.Fatalf("task_scores = %s, want []", view.TaskScores)
	}
}

func TestReleasesGetMissingAttemptResultRendersReason(t *testing.T) {
	p, store, project, release := releaseReviewGetFixture(t)
	result := finalizeV2(t, store, project, release, "static", v2Evidence(release, "static-reviewer", "agent", "static-model", "deterministic", releasecode.DispositionStructural, []releasecode.EvidenceFinding{}))
	// Break the attempt -> result link the way a partial purge would: the attempt
	// row still names a result that no longer exists.
	if _, err := store.DB().ExecContext(context.Background(), "DELETE FROM review_results WHERE id = ?", result.ID); err != nil {
		t.Fatalf("delete review result: %v", err)
	}

	got := decodeReleasesGetView(t, releasesGetRaw(t, p, release)).CodeReview
	if !got.Version2Available {
		t.Fatalf("version2 available = false; a missing result is not an unreadable read")
	}
	if len(got.Version2) != 1 {
		t.Fatalf("version2 = %+v, want one slot", got.Version2)
	}
	entry := got.Version2[0]
	if entry.Slot != "static" {
		t.Fatalf("slot = %q, want static", entry.Slot)
	}
	if !strings.Contains(entry.Reason, "unavailable") {
		t.Fatalf("reason = %q, want a missing-result reason", entry.Reason)
	}
	if entry.Disposition != "" || entry.ReviewerID != "" || entry.Complete {
		t.Fatalf("entry carried a verdict for a missing result: %+v", entry)
	}
}

func TestReleasesGetV2UnavailableIsDistinctFromEmpty(t *testing.T) {
	t.Run("read reports unavailable", func(t *testing.T) {
		p, release := releaseReviewGetFixtureWithStore(t, func(s storage.Store) storage.Store {
			return storeWithUnavailableAttemptRead{Store: s}
		})
		got := decodeReleasesGetView(t, releasesGetRaw(t, p, release)).CodeReview
		if got.Version2Available {
			t.Fatalf("version2 available = true, want false when the read reports unavailable")
		}
		if got.Version2Reason == "" {
			t.Fatalf("version2 unavailable without a reason")
		}
		if len(got.Version2) != 0 {
			t.Fatalf("version2 = %+v, want no entries", got.Version2)
		}
	})
	t.Run("read error fails the get", func(t *testing.T) {
		p, release := releaseReviewGetFixtureWithStore(t, func(s storage.Store) storage.Store {
			return storeWithFailingAttemptRead{Store: s}
		})
		args, err := json.Marshal(map[string]any{"action": "get", "release_id": release})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.HandleRequest(context.Background(), "releases", args); err == nil {
			t.Fatalf("a genuine attempt read error must fail the get, not render an empty section")
		}
	})
	t.Run("available but empty", func(t *testing.T) {
		p, release := releaseReviewGetFixtureWithStore(t, nil)
		got := decodeReleasesGetView(t, releasesGetRaw(t, p, release)).CodeReview
		if !got.Version2Available {
			t.Fatalf("version2 available = false, want true for an implemented read with no rows")
		}
		if got.Version2Reason != "" {
			t.Fatalf("version2 reason = %q, want empty", got.Version2Reason)
		}
		if len(got.Version2) != 0 {
			t.Fatalf("version2 = %+v, want no entries", got.Version2)
		}
	})
}

func TestReleasesGetExistingShapeUnchanged(t *testing.T) {
	p, _, project, release := releaseReviewGetFixture(t)
	raw := releasesGetRaw(t, p, release)

	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatalf("unmarshal top level: %v", err)
	}
	expected := []string{"id", "project_id", "name", "description", "status", "created_at", "updated_at", "task_scores", "code_review"}
	for _, key := range expected {
		if _, ok := top[key]; !ok {
			t.Fatalf("missing existing key %q in %s", key, raw)
		}
	}
	if len(top) != len(expected) {
		t.Fatalf("top-level keys = %v, want %v", top, expected)
	}
	if got := string(top["id"]); got != `"`+release+`"` {
		t.Fatalf("id = %s", got)
	}
	if got := string(top["project_id"]); got != `"`+project+`"` {
		t.Fatalf("project_id = %s", got)
	}
	if got := string(top["name"]); got != `"release"` {
		t.Fatalf("name = %s", got)
	}
	if got := string(top["description"]); got != `""` {
		t.Fatalf("description = %s", got)
	}
	if got := string(top["status"]); got != `"in_progress"` {
		t.Fatalf("status = %s", got)
	}
	if got := string(top["task_scores"]); got != "[]" {
		t.Fatalf("task_scores = %s, want []", got)
	}
	for _, key := range []string{"created_at", "updated_at"} {
		var ts string
		if err := json.Unmarshal(top[key], &ts); err != nil {
			t.Fatalf("%s not a string: %s", key, top[key])
		}
		if _, err := time.Parse(time.RFC3339Nano, ts); err != nil {
			t.Fatalf("%s not an RFC3339 timestamp: %q", key, ts)
		}
	}
}

func TestReleasesGetCorruptV2IsSlotLocal(t *testing.T) {
	p, store, project, release := releaseReviewGetFixture(t)
	finalizeV2(t, store, project, release, "static", v2Evidence(release, "rules", "", "", "deterministic", releasecode.DispositionStructural, nil))
	row := finalizeV2(t, store, project, release, "attest", v2Evidence(release, "reader", "human", "", "human", "approved", nil))
	for _, raw := range []string{"{", `{"evidence_version":2,"complete":true,"disposition":"approved"}`} {
		if _, err := store.DB().Exec("UPDATE review_results SET evidence_json=? WHERE id=?", raw, row.ID); err != nil {
			t.Fatal(err)
		}
		rows := decodeReleasesGetView(t, releasesGetRaw(t, p, release)).CodeReview.Version2
		if len(rows) != 2 || rows[0].Slot != "attest" || rows[0].Reason == "" || rows[0].Complete || !rows[1].Complete {
			t.Fatalf("corrupt slot not isolated: %+v", rows)
		}
	}
}
