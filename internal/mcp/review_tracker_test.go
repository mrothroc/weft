package mcp

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

type stubReviewResult struct {
	Disposition        string                  `json:"disposition"`
	Score              float64                 `json:"score"`
	Summary            string                  `json:"summary"`
	InScopeSummary     string                  `json:"in_scope_summary,omitempty"`
	Findings           []stubReviewFinding     `json:"findings"`
	OutOfScopeConcerns []stubOutOfScopeConcern `json:"out_of_scope_concerns,omitempty"`
}

type stubReviewFinding struct {
	Severity string `json:"severity"`
	Category string `json:"category"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
	Message  string `json:"message"`
}

type stubOutOfScopeConcern struct {
	Area           string `json:"area"`
	Description    string `json:"description"`
	WhyNotAFinding string `json:"why_not_a_finding"`
}

func TestReviewTracker_StartReturnsID(t *testing.T) {
	tr := NewReviewTracker(20, 10*time.Minute)
	id := tr.Start("code-review")
	if id == "" {
		t.Fatal("Start returned empty session ID")
	}
}

func TestReviewTracker_StartReturnsUniqueIDs(t *testing.T) {
	tr := NewReviewTracker(20, 10*time.Minute)
	id1 := tr.Start("code-review")
	id2 := tr.Start("design-review")
	if id1 == id2 {
		t.Fatalf("Start returned duplicate IDs: %s", id1)
	}
}

func TestReviewTracker_AppendAndGet(t *testing.T) {
	tr := NewReviewTracker(20, 10*time.Minute)
	id := tr.Start("code-review")

	tr.Append(id, "Starting review...")
	tr.Append(id, "Analyzing code...")

	status, err := tr.Get(id, 0)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if len(status.Messages) != 2 {
		t.Fatalf("expected 2 messages, got %d", len(status.Messages))
	}
	if status.Messages[0] != "Starting review..." {
		t.Errorf("message[0] = %q, want %q", status.Messages[0], "Starting review...")
	}
	if status.Cursor != 2 {
		t.Errorf("cursor = %d, want 2", status.Cursor)
	}
	if status.Done {
		t.Error("expected done=false")
	}
}

func TestReviewTracker_CursorPagination(t *testing.T) {
	tr := NewReviewTracker(20, 10*time.Minute)
	id := tr.Start("code-review")

	tr.Append(id, "msg1")
	tr.Append(id, "msg2")
	tr.Append(id, "msg3")

	// Get from cursor=0 returns all
	s, _ := tr.Get(id, 0)
	if len(s.Messages) != 3 {
		t.Fatalf("cursor=0: expected 3 messages, got %d", len(s.Messages))
	}
	if s.Cursor != 3 {
		t.Errorf("cursor=0: next cursor = %d, want 3", s.Cursor)
	}

	// Get from cursor=2 returns only new messages
	s, _ = tr.Get(id, 2)
	if len(s.Messages) != 1 {
		t.Fatalf("cursor=2: expected 1 message, got %d", len(s.Messages))
	}
	if s.Messages[0] != "msg3" {
		t.Errorf("cursor=2: message = %q, want %q", s.Messages[0], "msg3")
	}
	if s.Cursor != 3 {
		t.Errorf("cursor=2: next cursor = %d, want 3", s.Cursor)
	}

	// Get from cursor=3 returns empty
	s, _ = tr.Get(id, 3)
	if len(s.Messages) != 0 {
		t.Fatalf("cursor=3: expected 0 messages, got %d", len(s.Messages))
	}
}

func TestReviewTracker_Complete(t *testing.T) {
	tr := NewReviewTracker(20, 10*time.Minute)
	id := tr.Start("code-review")

	result := &stubReviewResult{
		Disposition: "APPROVED",
		Score:       85,
		Summary:     "Looks good",
	}
	tr.Complete(id, result, nil)

	status, _ := tr.Get(id, 0)
	if !status.Done {
		t.Error("expected done=true")
	}
	if status.Result == nil {
		t.Fatal("expected non-nil result")
	}
	got, ok := status.Result.(*stubReviewResult)
	if !ok {
		t.Fatalf("result type = %T, want *stubReviewResult", status.Result)
	}
	if got.Disposition != "APPROVED" {
		t.Errorf("disposition = %q, want APPROVED", got.Disposition)
	}
	if status.Error != "" {
		t.Errorf("expected empty error, got %q", status.Error)
	}
}

func TestReviewTracker_CompletePreservesThreeChannelResultJSON(t *testing.T) {
	tr := NewReviewTracker(20, 10*time.Minute)
	id := tr.Start("code-review")

	result := &stubReviewResult{
		Disposition:    "APPROVED",
		Score:          100,
		InScopeSummary: "No in-scope issues found.",
		Summary:        "No in-scope issues found.",
		Findings: []stubReviewFinding{{
			Severity: "INFO",
			Category: "OUT_OF_SCOPE",
			File:     "review tracker",
			Line:     1,
			Message:  "Out-of-scope concern in review tracker: separate cleanup noted",
		}},
		OutOfScopeConcerns: []stubOutOfScopeConcern{{
			Area:           "review tracker",
			Description:    "separate cleanup noted",
			WhyNotAFinding: "Outside submitted files",
		}},
	}
	tr.Complete(id, result, nil)

	status, err := tr.Get(id, 0)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	got, ok := status.Result.(*stubReviewResult)
	if !ok {
		t.Fatalf("result type = %T, want *stubReviewResult", status.Result)
	}
	if len(got.Findings) != 1 {
		t.Fatalf("findings count = %d, want 1", len(got.Findings))
	}
	if len(got.OutOfScopeConcerns) != 1 {
		t.Fatalf("out-of-scope concerns count = %d, want 1", len(got.OutOfScopeConcerns))
	}

	body, err := json.Marshal(status)
	if err != nil {
		t.Fatalf("marshal status: %v", err)
	}
	for _, want := range []string{`"findings":[`, `"out_of_scope_concerns":[`, `"in_scope_summary":"No in-scope issues found."`} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("status JSON missing %s: %s", want, string(body))
		}
	}
}

func TestReviewTracker_CompleteWithError(t *testing.T) {
	tr := NewReviewTracker(20, 10*time.Minute)
	id := tr.Start("code-review")

	tr.Complete(id, nil, fmt.Errorf("gate pipeline failed"))

	status, _ := tr.Get(id, 0)
	if !status.Done {
		t.Error("expected done=true")
	}
	if status.Error != "gate pipeline failed" {
		t.Errorf("error = %q, want %q", status.Error, "gate pipeline failed")
	}
}

func TestReviewTracker_GetUnknownSession(t *testing.T) {
	tr := NewReviewTracker(20, 10*time.Minute)
	_, err := tr.Get("nonexistent", 0)
	if err == nil {
		t.Fatal("expected error for unknown session")
	}
}

func TestReviewTracker_AppendUnknownSessionNoOp(t *testing.T) {
	tr := NewReviewTracker(20, 10*time.Minute)
	// Should not panic
	tr.Append("nonexistent", "msg")
}

func TestReviewTracker_List(t *testing.T) {
	tr := NewReviewTracker(20, 10*time.Minute)
	id1 := tr.Start("code-review")
	id2 := tr.Start("design-review")
	tr.Complete(id1, &stubReviewResult{Disposition: "APPROVED"}, nil)

	summaries := tr.List()
	if len(summaries) != 2 {
		t.Fatalf("expected 2 summaries, got %d", len(summaries))
	}
	if summaries[0].SessionID != id1 {
		t.Errorf("summary[0].SessionID = %q, want %q", summaries[0].SessionID, id1)
	}
	if summaries[0].GateName != "code-review" {
		t.Errorf("summary[0].GateName = %q, want %q", summaries[0].GateName, "code-review")
	}
	if !summaries[0].Done {
		t.Error("summary[0] should be done")
	}
	if summaries[1].SessionID != id2 {
		t.Errorf("summary[1].SessionID = %q, want %q", summaries[1].SessionID, id2)
	}
	if summaries[1].Done {
		t.Error("summary[1] should not be done")
	}
}

func TestReviewTracker_LRU_MaxSizeEviction(t *testing.T) {
	tr := NewReviewTracker(3, 10*time.Minute)

	// Fill to maxSize with completed reviews
	ids := make([]string, 4)
	for i := 0; i < 4; i++ {
		ids[i] = tr.Start("code-review")
		tr.Complete(ids[i], &stubReviewResult{Disposition: "APPROVED"}, nil)
	}

	// The oldest completed review should be evicted
	_, err := tr.Get(ids[0], 0)
	if err == nil {
		t.Error("expected oldest review to be evicted")
	}

	// The newer ones should still be present
	for i := 1; i < 4; i++ {
		_, err := tr.Get(ids[i], 0)
		if err != nil {
			t.Errorf("review %d should still exist: %v", i, err)
		}
	}
}

func TestReviewTracker_LRU_InProgressNeverEvicted(t *testing.T) {
	tr := NewReviewTracker(2, 10*time.Minute)

	// Create 3 in-progress reviews (exceeds maxSize)
	ids := make([]string, 3)
	for i := 0; i < 3; i++ {
		ids[i] = tr.Start("code-review")
	}

	// All should still be present — in-progress reviews are never evicted
	for i, id := range ids {
		_, err := tr.Get(id, 0)
		if err != nil {
			t.Errorf("in-progress review %d should not be evicted: %v", i, err)
		}
	}

	summaries := tr.List()
	if len(summaries) != 3 {
		t.Errorf("expected 3 summaries, got %d", len(summaries))
	}
}

func TestReviewTracker_InProgressTTLExpiresOrphanedSessions(t *testing.T) {
	tr := NewReviewTracker(20, 10*time.Minute).WithInProgressTTL(50 * time.Millisecond)

	id := tr.Start("plan-review")
	status, err := tr.Get(id, 0)
	if err != nil {
		t.Fatalf("Get active session: %v", err)
	}
	if status.ExpiresAt == nil {
		t.Fatalf("active session missing expires_at")
	}
	if status.CleanupStrategy == "" {
		t.Fatalf("active session missing cleanup_strategy")
	}
	if status.ReviewSource.ReviewKind != "plan" {
		t.Fatalf("review kind = %q, want plan", status.ReviewSource.ReviewKind)
	}

	time.Sleep(60 * time.Millisecond)
	tr.Start("design-review") // lazy cleanup trigger

	if _, err := tr.Get(id, 0); err == nil {
		t.Fatal("expected orphaned in-progress session to expire")
	}
}

func TestReviewTracker_LRU_TTLExpiry(t *testing.T) {
	tr := NewReviewTracker(20, 50*time.Millisecond)

	id1 := tr.Start("code-review")
	tr.Complete(id1, &stubReviewResult{Disposition: "APPROVED"}, nil)

	// Wait for TTL to expire
	time.Sleep(60 * time.Millisecond)

	// Start a new review to trigger eviction
	tr.Start("design-review")

	// The expired review should be evicted
	_, err := tr.Get(id1, 0)
	if err == nil {
		t.Error("expected TTL-expired review to be evicted")
	}
}

func TestReviewTracker_LRU_OrderPreservation(t *testing.T) {
	tr := NewReviewTracker(5, 10*time.Minute)

	id1 := tr.Start("code-review")
	id2 := tr.Start("design-review")
	id3 := tr.Start("plan-review")

	tr.Complete(id1, &stubReviewResult{}, nil)
	// id2 stays in-progress
	tr.Complete(id3, &stubReviewResult{}, nil)

	summaries := tr.List()
	if len(summaries) != 3 {
		t.Fatalf("expected 3 summaries, got %d", len(summaries))
	}
	// Order should be preserved: id1, id2, id3
	if summaries[0].SessionID != id1 {
		t.Errorf("order[0] = %s, want %s", summaries[0].SessionID, id1)
	}
	if summaries[1].SessionID != id2 {
		t.Errorf("order[1] = %s, want %s", summaries[1].SessionID, id2)
	}
	if summaries[2].SessionID != id3 {
		t.Errorf("order[2] = %s, want %s", summaries[2].SessionID, id3)
	}
}

func TestReviewTracker_Concurrent(t *testing.T) {
	tr := NewReviewTracker(100, 10*time.Minute)
	id := tr.Start("code-review")

	var wg sync.WaitGroup
	const goroutines = 50

	// Parallel appends
	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func(n int) {
			defer wg.Done()
			tr.Append(id, fmt.Sprintf("msg-%d", n))
		}(i)
	}
	wg.Wait()

	// Verify all messages captured
	status, err := tr.Get(id, 0)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if len(status.Messages) != goroutines {
		t.Errorf("expected %d messages, got %d", goroutines, len(status.Messages))
	}

	// Parallel Get + Append
	wg.Add(goroutines * 2)
	for i := 0; i < goroutines; i++ {
		go func(n int) {
			defer wg.Done()
			tr.Append(id, fmt.Sprintf("extra-%d", n))
		}(i)
		go func() {
			defer wg.Done()
			tr.Get(id, 0)
		}()
	}
	wg.Wait()

	// Parallel Start + Complete
	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func() {
			defer wg.Done()
			sid := tr.Start("concurrent-review")
			tr.Complete(sid, &stubReviewResult{Disposition: "APPROVED"}, nil)
		}()
	}
	wg.Wait()

	summaries := tr.List()
	// Original + goroutines new reviews
	if len(summaries) < goroutines {
		t.Errorf("expected at least %d summaries, got %d", goroutines, len(summaries))
	}
}

// === cloud liveness enrichment ===
//
// AttachCloudSession + a wired CloudStatusFetcher must let Get surface
// the cloud-side liveness fields. Tests pin the contract:
//
//   - Without cloud_session_id linkage: no cloud fields, no fetch attempted.
//   - With linkage + healthy fetch: LastProgressAt / NoProgressForSeconds
//     reflect the cloud snapshot.
//   - With linkage + DiagnosticCode: surfaces top-level diagnostic.
//   - Fetcher error: cloud fields stay unset; local status is unchanged.
//   - Get holds the tracker lock only over local data, not the HTTP call.

type fakeCloudFetcher struct {
	snap *CloudStatusSnapshot
	err  error
	// hitCount lets us assert that Get did (or did NOT) reach the fetcher.
	hitCount int
	mu       sync.Mutex
}

func (f *fakeCloudFetcher) Fetch(sessionID string) (*CloudStatusSnapshot, error) {
	f.mu.Lock()
	f.hitCount++
	f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	return f.snap, nil
}

func TestReviewTracker_NoCloudLinkage_NoEnrichment(t *testing.T) {
	fetcher := &fakeCloudFetcher{snap: &CloudStatusSnapshot{
		State: "STREAMING",
	}}
	tr := NewReviewTracker(20, time.Minute).WithCloudStatusFetcher(fetcher)
	id := tr.Start("code-review")

	status, err := tr.Get(id, 0)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if status.CloudSessionID != "" {
		t.Errorf("CloudSessionID should be empty when not attached, got %q", status.CloudSessionID)
	}
	if status.LastProgressAt != nil {
		t.Error("LastProgressAt should be nil when no cloud session linked")
	}
	if fetcher.hitCount != 0 {
		t.Errorf("Fetcher should NOT be called without cloud linkage, called %d times", fetcher.hitCount)
	}
}

func TestReviewTracker_CloudEnrichment_HealthySession(t *testing.T) {
	progressAt := time.Now().Add(-5 * time.Second)
	fetcher := &fakeCloudFetcher{snap: &CloudStatusSnapshot{
		State:          "TOOL_CALL_PENDING",
		LastProgressAt: &progressAt,
	}}
	tr := NewReviewTracker(20, time.Minute).WithCloudStatusFetcher(fetcher)
	id := tr.Start("code-review")
	tr.AttachCloudSession(id, "cloud-sess-123")

	status, err := tr.Get(id, 0)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if status.CloudSessionID != "cloud-sess-123" {
		t.Errorf("CloudSessionID = %q, want cloud-sess-123", status.CloudSessionID)
	}
	if status.LastProgressAt == nil || !status.LastProgressAt.Equal(progressAt) {
		t.Errorf("LastProgressAt = %v, want %v", status.LastProgressAt, progressAt)
	}
	if status.NoProgressForSeconds == nil {
		t.Fatal("NoProgressForSeconds should be set when LastProgressAt is present")
	}
	if *status.NoProgressForSeconds < 4 || *status.NoProgressForSeconds > 10 {
		t.Errorf("NoProgressForSeconds = %d, want ~5", *status.NoProgressForSeconds)
	}
	if status.DiagnosticCode != "" {
		t.Errorf("Healthy session should have no diagnostic code, got %q", status.DiagnosticCode)
	}
	if fetcher.hitCount != 1 {
		t.Errorf("Fetcher should be called exactly once, got %d", fetcher.hitCount)
	}
}

func TestReviewTracker_CloudEnrichment_InactivityTimeoutSurfaced(t *testing.T) {
	progressAt := time.Now().Add(-90 * time.Second)
	fetcher := &fakeCloudFetcher{snap: &CloudStatusSnapshot{
		State:                      "ERROR",
		Terminal:                   true,
		LastProgressAt:             &progressAt,
		DiagnosticCode:             "tool_call_inactivity_timeout",
		DiagnosticMessage:          "tool call inactivity timeout: session=s call_id=c tool=submit_review waited=60s",
		InactivityThresholdSeconds: 60,
	}}
	tr := NewReviewTracker(20, time.Minute).WithCloudStatusFetcher(fetcher)
	id := tr.Start("code-review")
	tr.AttachCloudSession(id, "cloud-sess-xyz")

	status, err := tr.Get(id, 0)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if status.DiagnosticCode != "tool_call_inactivity_timeout" {
		t.Errorf("DiagnosticCode = %q, want tool_call_inactivity_timeout", status.DiagnosticCode)
	}
	if status.DiagnosticMessage == "" {
		t.Error("DiagnosticMessage should be populated alongside the code")
	}
	if status.NoProgressForSeconds == nil || *status.NoProgressForSeconds < 60 {
		t.Errorf("NoProgressForSeconds = %v, want >= 60 (stalled past threshold)", status.NoProgressForSeconds)
	}
}

func TestReviewTracker_CloudFetchError_DegradesGracefully(t *testing.T) {
	// A cloud fetcher that returns an error must not break local status.
	// This is the "hung cloud status endpoint cannot break local OODA"
	// invariant.
	fetcher := &fakeCloudFetcher{err: fmt.Errorf("cloud unavailable")}
	tr := NewReviewTracker(20, time.Minute).WithCloudStatusFetcher(fetcher)
	id := tr.Start("code-review")
	tr.AttachCloudSession(id, "cloud-sess-broken")
	tr.Append(id, "local progress message")

	status, err := tr.Get(id, 0)
	if err != nil {
		t.Fatalf("Get must return local status even when cloud fetch fails: %v", err)
	}
	if len(status.Messages) != 1 {
		t.Errorf("local messages should be preserved, got %d", len(status.Messages))
	}
	if status.CloudSessionID != "cloud-sess-broken" {
		t.Errorf("CloudSessionID should still be set, got %q", status.CloudSessionID)
	}
	if status.LastProgressAt != nil {
		t.Error("LastProgressAt should be nil after cloud fetch failure")
	}
	if status.DiagnosticCode != "" {
		t.Error("DiagnosticCode should be empty after cloud fetch failure")
	}
}

func TestReviewTracker_AttachCloudSessionUnknownLocal_NoOp(t *testing.T) {
	tr := NewReviewTracker(20, time.Minute)
	// Should not panic, should not produce an error path.
	tr.AttachCloudSession("never-started", "cloud-x")
}

func TestReviewTracker_GetReleasesLockBeforeFetch(t *testing.T) {
	// Concurrency check: Get must release the tracker mutex before
	// invoking the cloud fetcher. A blocking fetcher would otherwise
	// freeze every other tracker operation.
	blockCh := make(chan struct{})
	fetcher := &blockingFetcher{block: blockCh, snap: &CloudStatusSnapshot{State: "STREAMING"}}
	tr := NewReviewTracker(20, time.Minute).WithCloudStatusFetcher(fetcher)
	id := tr.Start("code-review")
	tr.AttachCloudSession(id, "cloud-blocking")

	getDone := make(chan struct{})
	go func() {
		_, _ = tr.Get(id, 0) // will block in fetcher
		close(getDone)
	}()

	// While Get is blocked in the fetcher, another tracker operation
	// must still succeed. If Get held the mutex over the fetch, this
	// would deadlock.
	otherID := tr.Start("code-review")
	if otherID == "" {
		t.Fatal("Start should succeed while Get is blocked in cloud fetch")
	}

	// Unblock the fetcher so the goroutine can exit.
	close(blockCh)
	<-getDone
}

type blockingFetcher struct {
	block chan struct{}
	snap  *CloudStatusSnapshot
}

func (b *blockingFetcher) Fetch(sessionID string) (*CloudStatusSnapshot, error) {
	<-b.block
	return b.snap, nil
}

// === per-session metadata side channel ===
//
// Generic tracker metadata is independent of plugin response diagnostics.
// The tracker is a pure pass-through; these tests pin that contract.
//
//   - SetMetadata surfaces on subsequent Get as ReviewStatus.Meta.
//   - Sessions that never call SetMetadata serialize with NO `_meta` key
//     on the wire (preserves designs/releases async wire shape).
//   - Last-write-wins on repeated SetMetadata.
//   - SetMetadata on an unknown session is a no-op (matches AttachCloudSession).

func TestReviewTracker_SetMetadata_SurfacedOnGet(t *testing.T) {
	tr := NewReviewTracker(20, 10*time.Minute)
	id := tr.Start("code-review")
	meta := map[string]any{
		"root":   "/abs/projectRoot",
		"inputs": []string{"/abs/projectRoot/file.go"},
		"hint":   "If these absolute paths do not match your worktree, ...",
	}
	tr.SetMetadata(id, meta)

	status, err := tr.Get(id, 0)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if status.Meta == nil {
		t.Fatal("expected Meta to be populated after SetMetadata")
	}
	if got, _ := status.Meta["root"].(string); got != "/abs/projectRoot" {
		t.Errorf("Meta[root] = %q, want %q", got, "/abs/projectRoot")
	}
	if got, _ := status.Meta["hint"].(string); got == "" {
		t.Error("Meta[hint] should be set")
	}
	resolved, ok := status.Meta["inputs"].([]string)
	if !ok || len(resolved) != 1 || resolved[0] != "/abs/projectRoot/file.go" {
		t.Errorf("Meta[inputs] = %v, want [/abs/projectRoot/file.go]", status.Meta["inputs"])
	}
}

// TestReviewTracker_NoMetadata_OmitFromJSON pins the wire-shape invariant
// for designs/releases async sessions: a tracker session that NEVER calls
// SetMetadata must serialize with no `_meta` key. This protects existing
// async callers (designs.review, releases.review) from a future refactor
// that mistakenly defaults `metadata` to a non-nil empty map.
func TestReviewTracker_NoMetadata_OmitFromJSON(t *testing.T) {
	tr := NewReviewTracker(20, 10*time.Minute)
	id := tr.Start("design-review")

	status, err := tr.Get(id, 0)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if status.Meta != nil {
		t.Errorf("Meta should be nil when SetMetadata never called, got %v", status.Meta)
	}

	body, err := json.Marshal(status)
	if err != nil {
		t.Fatalf("marshal status: %v", err)
	}
	if strings.Contains(string(body), `"_meta"`) {
		t.Fatalf("serialized status must NOT contain _meta key when unset: %s", body)
	}
}

// TestReviewTracker_SetMetadata_LastWriteWins confirms repeated SetMetadata
// calls overwrite each other rather than merging. Pins the documented
// last-write-wins contract on the method.
func TestReviewTracker_SetMetadata_LastWriteWins(t *testing.T) {
	tr := NewReviewTracker(20, 10*time.Minute)
	id := tr.Start("code-review")
	tr.SetMetadata(id, map[string]any{"k": "v1"})
	tr.SetMetadata(id, map[string]any{"k": "v2"})

	status, err := tr.Get(id, 0)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got, _ := status.Meta["k"].(string); got != "v2" {
		t.Errorf("Meta[k] = %q, want %q (last write should win)", got, "v2")
	}
}

// TestReviewTracker_SetMetadata_UnknownSession_NoOp matches AttachCloudSession's
// silent-no-op behavior so an evicted-session-mid-flight call cannot panic and
// cannot leak metadata onto an unrelated session.
func TestReviewTracker_SetMetadata_UnknownSession_NoOp(t *testing.T) {
	tr := NewReviewTracker(20, 10*time.Minute)
	// Must not panic. Must not silently create a phantom session.
	tr.SetMetadata("never-started", map[string]any{"k": "v"})

	// A real session afterwards still has nil Meta — the no-op did not
	// stash the metadata anywhere stateful.
	id := tr.Start("code-review")
	status, err := tr.Get(id, 0)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if status.Meta != nil {
		t.Errorf("Meta on fresh session should be nil, got %v", status.Meta)
	}
}

// TestReviewTracker_SetMetadata_NilClearsMeta exercises the documented
// "pass nil to clear" branch of the SetMetadata contract — useful for a
// caller that wants to drop the `_meta` key from the wire after first
// setting it (no current caller does this, but the contract supports it).
func TestReviewTracker_SetMetadata_NilClearsMeta(t *testing.T) {
	tr := NewReviewTracker(20, 10*time.Minute)
	id := tr.Start("code-review")
	tr.SetMetadata(id, map[string]any{"k": "v"})
	tr.SetMetadata(id, nil)

	status, err := tr.Get(id, 0)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if status.Meta != nil {
		t.Errorf("Meta should be nil after SetMetadata(nil), got %v", status.Meta)
	}
}

// TestReviewTracker_SetMetadata_DefensiveCopy_CallerMutationIsolated is
// the acceptance test for defensive copying in SetMetadata. SetMetadata previously
// stored the caller's map by reference, so a caller that retained the map
// and mutated it AFTER the call would silently corrupt the tracker's view
// of the metadata. The new contract: SetMetadata defensively copies the
// supplied map before storing it, so a post-call mutation by the caller
// is NOT observable on subsequent Get calls.
//
// The fixture writes meta, mutates two keys (add + overwrite) on the
// caller's map, then re-reads via Get and asserts the tracker still
// returns the snapshot taken at SetMetadata time.
func TestReviewTracker_SetMetadata_DefensiveCopy_CallerMutationIsolated(t *testing.T) {
	tr := NewReviewTracker(20, 10*time.Minute)
	id := tr.Start("code-review")

	original := map[string]any{
		"root": "/abs/project",
		"hint": "original hint",
	}
	tr.SetMetadata(id, original)

	// Caller mutates the map AFTER the call. Under the earlier
	// share-by-reference contract this would have silently mutated
	// tracker state too; the defensive copy must isolate the tracker.
	original["root"] = "/totally/different/path"
	original["hint"] = "mutated hint"
	original["new_key"] = "injected after SetMetadata"
	delete(original, "hint")

	status, err := tr.Get(id, 0)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if status.Meta == nil {
		t.Fatal("Meta should still be populated after caller mutated their copy")
	}
	if got, _ := status.Meta["root"].(string); got != "/abs/project" {
		t.Errorf("tracker root = %q, want original %q (caller-side mutation leaked into tracker)", got, "/abs/project")
	}
	if got, _ := status.Meta["hint"].(string); got != "original hint" {
		t.Errorf("tracker hint = %q, want original %q (caller-side delete leaked into tracker)", got, "original hint")
	}
	if _, present := status.Meta["new_key"]; present {
		t.Errorf("tracker leaked caller's post-call insertion: new_key = %v", status.Meta["new_key"])
	}
}

// TestReviewTracker_MaxSizeEviction_MixedSurvivingSet pins the exact set of
// sessions that survive max-size eviction when completed and in-progress
// entries are interleaved. It guards the O(N) single-pass rebuild against any
// behavioral drift from the prior O(N^2) repeated-shift implementation:
//   - the OLDEST completed entries are evicted first (insertion order),
//   - in-progress entries are NEVER evicted (and never count toward the
//     excess), so the tracker can legitimately stay above maxSize when there
//     aren't enough completed entries to drop,
//   - relative order of survivors is preserved.
func TestReviewTracker_MaxSizeEviction_MixedSurvivingSet(t *testing.T) {
	tr := NewReviewTracker(3, 10*time.Minute)

	// Insertion order: c0(done) p1(in-progress) c2(done) c3(done) p4(in-progress) c5(done)
	// Five entries with a max of 3 => excess = 6 - 3 = 3 completed must go.
	// Completed entries oldest-first are c0, c2, c3 (then c5). In-progress
	// p1 and p4 are immune. So eviction drops c0, c2, c3 — the three oldest
	// completed — leaving p1, p4, c5.
	c0 := tr.Start("code-review")
	tr.Complete(c0, &stubReviewResult{Disposition: "APPROVED"}, nil)
	p1 := tr.Start("design-review") // in-progress
	c2 := tr.Start("code-review")
	tr.Complete(c2, &stubReviewResult{Disposition: "APPROVED"}, nil)
	c3 := tr.Start("code-review")
	tr.Complete(c3, &stubReviewResult{Disposition: "APPROVED"}, nil)
	p4 := tr.Start("plan-review") // in-progress
	c5 := tr.Start("code-review")
	tr.Complete(c5, &stubReviewResult{Disposition: "APPROVED"}, nil)

	evicted := map[string]string{c0: "c0", c2: "c2", c3: "c3"}
	survivors := map[string]string{p1: "p1", p4: "p4", c5: "c5"}

	for id, label := range evicted {
		if _, err := tr.Get(id, 0); err == nil {
			t.Errorf("expected %s (oldest completed) to be evicted", label)
		}
	}
	for id, label := range survivors {
		if _, err := tr.Get(id, 0); err != nil {
			t.Errorf("expected %s to survive eviction: %v", label, err)
		}
	}

	// Order of survivors must be preserved: p1, p4, c5.
	summaries := tr.List()
	if len(summaries) != 3 {
		t.Fatalf("expected 3 survivors, got %d", len(summaries))
	}
	wantOrder := []string{p1, p4, c5}
	for i, want := range wantOrder {
		if summaries[i].SessionID != want {
			t.Errorf("survivor order[%d] = %s, want %s (%s)", i, summaries[i].SessionID, want, survivors[want])
		}
	}
}

// TestReviewTracker_MaxSizeEviction_OldestExactCount verifies that when ALL
// entries are completed, exactly the oldest `len-maxSize` are evicted and the
// newest maxSize survive in order — the canonical LRU contract that the
// single-pass rebuild must reproduce.
func TestReviewTracker_MaxSizeEviction_OldestExactCount(t *testing.T) {
	const maxSize, total = 4, 10
	tr := NewReviewTracker(maxSize, 10*time.Minute)

	ids := make([]string, total)
	for i := 0; i < total; i++ {
		ids[i] = tr.Start("code-review")
		tr.Complete(ids[i], &stubReviewResult{Disposition: "APPROVED"}, nil)
	}

	// Oldest total-maxSize should be gone.
	for i := 0; i < total-maxSize; i++ {
		if _, err := tr.Get(ids[i], 0); err == nil {
			t.Errorf("expected oldest review #%d to be evicted", i)
		}
	}
	// Newest maxSize survive in original order.
	summaries := tr.List()
	if len(summaries) != maxSize {
		t.Fatalf("expected %d survivors, got %d", maxSize, len(summaries))
	}
	for i := 0; i < maxSize; i++ {
		want := ids[total-maxSize+i]
		if summaries[i].SessionID != want {
			t.Errorf("survivor[%d] = %s, want %s", i, summaries[i].SessionID, want)
		}
	}
}

// BenchmarkReviewTracker_MaxSizeEviction exercises the eviction hot path under
// sustained max-size pressure: a small cap with a steady stream of completed
// sessions, so every Start triggers an eviction. With the prior O(N^2) loop the
// per-op cost grew with the number of entries shifted; the single-pass rebuild
// keeps it O(N).
func BenchmarkReviewTracker_MaxSizeEviction(b *testing.B) {
	tr := NewReviewTracker(64, 24*time.Hour) // long TTL so only max-size pressure evicts
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		id := tr.Start("code-review")
		tr.Complete(id, &stubReviewResult{Disposition: "APPROVED"}, nil)
	}
}

// The completed payload's path diagnostics are independent of generic tracker metadata.
func TestReviewTrackerFixturesUseRenamedPathResolution(t *testing.T) {
	tracker := NewReviewTracker(20, time.Minute)
	id := tracker.Start("probe")
	payload := map[string]any{"path_resolution": map[string]any{"daemon_cwd": "/example", "files_resolved_from": []string{"/example/file"}, "agent_hint": "verify paths"}}
	tracker.Complete(id, payload, nil)
	status, err := tracker.Get(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]json.RawMessage
	if err = json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	if _, exists := wire["_meta"]; exists {
		t.Fatal("payload diagnostics leaked into tracker metadata")
	}
	var result map[string]json.RawMessage
	if err = json.Unmarshal(wire["result"], &result); err != nil {
		t.Fatal(err)
	}
	if result["path_resolution"] == nil || result["_meta"] != nil {
		t.Fatalf("payload contract changed: %s", raw)
	}
}
