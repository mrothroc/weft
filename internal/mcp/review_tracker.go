package mcp

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
)

// ErrUnknownReviewSession is returned by ReviewTracker.Get when the
// requested session ID is not present in the in-process tracker.
// HandleReviewStatus uses errors.Is against this sentinel to decide
// whether to fall through to the cloud-backed ReviewStatusForwarder.
// Distinct from ErrReviewStatusBackendUnreachable (defined in
// review_status_http.go) so callers can tell "session does not exist"
// apart from "I cannot tell you because the backend is down".
var ErrUnknownReviewSession = errors.New("unknown review session")

// CloudStatusSnapshot is the shape returned by a CloudStatusFetcher.
// It mirrors the cloud GET /review/sessions/{id}/status response body
// closely so the tracker's status surface can copy fields straight onto
// ReviewStatus without re-decoding.
type CloudStatusSnapshot struct {
	State                      string     `json:"state"`
	Terminal                   bool       `json:"terminal"`
	LastProgressAt             *time.Time `json:"last_progress_at,omitempty"`
	DiagnosticCode             string     `json:"diagnostic_code,omitempty"`
	DiagnosticMessage          string     `json:"diagnostic_message,omitempty"`
	InactivityThresholdSeconds int        `json:"inactivity_threshold_seconds"`
}

// CloudStatusFetcher fetches a single status snapshot from the remote provider
// for the given session. Implementations are expected to
// be cheap (one HTTP GET) and to time out aggressively so a hung cloud
// status endpoint cannot stall the local status response.
//
// NOT consolidated with ReviewStatusForwarder (see review_status.go)
// ---------------------------------------------------------------------------
//
// This package also declares a sibling interface, ReviewStatusForwarder
// (review_status.go), with shape
// `FetchPersisted(ctx, sessionID) (*PersistedReviewStatus, error)`. Both
// reach the SAME cloud BFF GET /review/sessions/{id}/status endpoint,
// but they serve genuinely different code paths and an earlier design
// decision kept them separate rather than force one shape:
//
//   - CloudStatusFetcher (this interface): called on tracker HIT for a
//     review that was attached to a cloud session via
//     AttachCloudSession — the caller already has the SSE-streamed
//     messages locally and wants to ENRICH the local ReviewStatus with
//     liveness fields (LastProgressAt, inactivity threshold,
//     DiagnosticCode/Message). CloudStatusSnapshot is a liveness
//     slice, not a terminal one.
//
//   - ReviewStatusForwarder (review_status.go): called on tracker MISS —
//     the session is not in the in-process tracker, so the caller
//     wants the terminal / persisted answer (verdict, completed_at,
//     findings, diagnostic). PersistedReviewStatus carries the
//     BQ-backed terminal slice.
//
// Forcing one interface would either make CloudStatusFetcher callers
// pay for terminal fields they ignore, or make ReviewStatusForwarder
// consumers re-call to populate liveness fields the BQ-fallback path
// doesn't even own. The two surfaces are different by design.
//
// Cross-reference: the cloud plugin's matching interface and decline-with-
// cross-link rationale live in the cloud plugin's MCP surface alongside
// the same PersistedReviewStatus / ReviewStatusForwarder pair. The two
// repos carry the same rationale symmetrically; this block is the
// weft-side mirror.
type CloudStatusFetcher interface {
	Fetch(sessionID string) (*CloudStatusSnapshot, error)
}

// ReviewTracker manages active and completed async reviews.
// It is shared across code, designs, and releases tools.
type ReviewTracker struct {
	mu            sync.Mutex
	reviews       map[string]*activeReview
	order         []string      // insertion order for LRU eviction
	maxSize       int           // max completed reviews to retain
	ttl           time.Duration // TTL for completed reviews
	inProgressTTL time.Duration // optional TTL for orphaned in-progress reviews
	// cloudFetcher is optional. When set, Get enriches the returned
	// ReviewStatus with cloud liveness fields if the review has been
	// linked via AttachCloudSession. Configured at construction so the
	// status surface doesn't need to know about HTTP clients.
	cloudFetcher CloudStatusFetcher
}

type activeReview struct {
	sessionID string
	gateName  string
	messages  []string
	result    any
	err       error
	done      bool
	startedAt time.Time
	doneAt    time.Time
	// When the review is backed by a cloud session (Mode 2/3), the gate
	// registers the cloud sessionID via AttachCloudSession so the local
	// status surface can join the local progress feed with the cloud
	// liveness snapshot from GET /review/sessions/{id}/status. The status
	// URL itself is resolved by the CloudStatusFetcher implementation —
	// the tracker only needs the session ID for correlation.
	cloudSessionID string
	// Per-session metadata side channel. Populated by the originating tool
	// via SetMetadata to surface request-time provenance (e.g. the code
	// tool's daemon-CWD envelope) symmetrically on the sync and async
	// paths. The tracker itself never reads or interprets the map — it is
	// a pure pass-through to ReviewStatus.Meta. Nil until SetMetadata is
	// called; designs and releases tools never call SetMetadata so their
	// async responses keep the original wire shape (no `_meta` key, see
	// omitempty on ReviewStatus.Meta).
	metadata map[string]any
}

// ReviewStatus is returned by Get for a specific review session.
//
// The optional cloud-liveness fields below are populated when the review
// is backed by a cloud session AND a CloudStatusFetcher was wired into
// the tracker (TrackerOption.WithCloudStatusFetcher). They surface the
// per-tool-call wait state that the cloud executor's status endpoint
// exposes, so clients can answer "is this stalled or just slow?" without
// inferring from SSE keepalives.
type ReviewStatus struct {
	SessionID       string           `json:"session_id"`
	GateName        string           `json:"gate_name,omitempty"`
	Messages        []string         `json:"messages"`
	Cursor          int              `json:"cursor"`
	Done            bool             `json:"done"`
	Result          any              `json:"result,omitempty"`
	Error           string           `json:"error,omitempty"`
	StartedAt       time.Time        `json:"started_at,omitempty"`
	ExpiresAt       *time.Time       `json:"expires_at,omitempty"`
	CleanupStrategy string           `json:"cleanup_strategy,omitempty"`
	ReviewSource    ReviewSourceInfo `json:"review_source,omitempty"`

	// CloudSessionID is the remote provider's session ID for this review,
	// distinct from the local SessionID above. Empty for purely-local
	// reviews. Surfaced so callers can correlate logs across local +
	// cloud layers.
	CloudSessionID string `json:"cloud_session_id,omitempty"`

	// LastProgressAt is the most recent observable transition timestamp
	// reported by the cloud status endpoint (session UpdatedAt or any
	// per-tool-call wait-state ObservedAt, whichever is fresher).
	LastProgressAt *time.Time `json:"last_progress_at,omitempty"`

	// NoProgressForSeconds is derived from LastProgressAt at the moment
	// the cloud status was fetched. A pointer so the absence (cloud not
	// queried) is distinguishable from "0 seconds since progress".
	NoProgressForSeconds *int `json:"no_progress_for_seconds,omitempty"`

	// DiagnosticCode classifies the top-level cloud diagnostic when the
	// session is in ERROR (e.g. "tool_call_inactivity_timeout",
	// "tool_call_delivery_failed"). Empty when the cloud session is
	// healthy or hasn't been queried.
	DiagnosticCode string `json:"diagnostic_code,omitempty"`

	// DiagnosticMessage is the human-readable companion to DiagnosticCode.
	DiagnosticMessage string `json:"diagnostic_message,omitempty"`

	// Verdict is the persisted terminal verdict from the cloud-side
	// review session (e.g. APPROVED, NEEDS_REVISION, ERROR). Populated
	// only when the status came from the cloud BQ fallback path (the
	// session was unknown to the in-process tracker but the cloud had
	// a persisted row). Empty for in-tracker sessions, which surface
	// the verdict via Result instead.
	Verdict string `json:"verdict,omitempty"`

	// CompletedAt is the persisted completion timestamp from the cloud
	// session record. Populated only on cloud BQ fallback (otherwise
	// in-tracker sessions are queried by Done + result timestamp).
	CompletedAt *time.Time `json:"completed_at,omitempty"`

	// FindingsCount is the persisted number of findings recorded by the
	// cloud-side reviewer. Pointer so a value of zero (clean review)
	// remains distinguishable from "not surfaced by this fallback".
	// Populated only on cloud BQ fallback.
	FindingsCount *int64 `json:"findings_count,omitempty"`

	// Findings is the persisted STRUCTURED review findings surfaced on the
	// cloud BQ-fallback path. Before this field was introduced,
	// `*action=status` for an evicted session returned only the
	// FindingsCount rollup and an empty Messages list — agents got a verdict
	// with no actionable detail. Now the findings ride this field (the
	// synchronous review path surfaces them via Result; the persisted path
	// uses this typed field), so designs action=status returns structured
	// findings instead of messages:[]. Empty for in-tracker sessions and
	// sessions the cloud persisted without structured findings. Uses the
	// core-local reviewFinding type (review_helpers.go) to avoid a plugin
	// dependency (core-purity guard).
	Findings []reviewFinding `json:"findings,omitempty"`

	// Meta is a tool-owned per-session metadata side channel populated via
	// ReviewTracker.SetMetadata. The tracker is a pure pass-through (no
	// interpretation); shape and semantics are defined by the originating
	// tool. The JSON tag intentionally matches the `_meta` key the code
	// tool's sync envelope uses (the SDLC plugin's code tool
	// wrapWithDaemonCWDMeta helper) so the sync and async response shapes
	// carry identical provenance keys.
	//
	// Added to close the symmetric failure mode where the code-review sync
	// path attached daemon-CWD provenance but the async path
	// (sessionID + tracker.Complete) did not. Designs and releases async
	// tools do NOT call SetMetadata, so `omitempty` keeps their wire shape
	// unchanged (no spurious empty `_meta` object on the wire).
	//
	// NOT populated on the cloud BQ-fallback path
	// (persistedReviewStatusToReviewStatus): daemon-CWD is a local-process
	// concept and has no meaning once the in-process tracker has evicted
	// the session; persisting it to BQ would be misleading by the time
	// anyone reads it.
	Meta map[string]any `json:"_meta,omitempty"`
}

// ReviewSummary is returned by List for all tracked reviews.
type ReviewSummary struct {
	SessionID string    `json:"session_id"`
	GateName  string    `json:"gate_name"`
	StartedAt time.Time `json:"started_at"`
	Done      bool      `json:"done"`
}

// NewReviewTracker creates a tracker with the given capacity and TTL.
func NewReviewTracker(maxSize int, ttl time.Duration) *ReviewTracker {
	return &ReviewTracker{
		reviews: make(map[string]*activeReview),
		maxSize: maxSize,
		ttl:     ttl,
	}
}

// WithInProgressTTL enables expiration for orphaned in-progress review
// sessions. A zero or negative value disables in-progress expiration, preserving
// the historic "never evict active reviews for max-size pressure" behavior used
// by tests and short-lived local sessions.
func (t *ReviewTracker) WithInProgressTTL(ttl time.Duration) *ReviewTracker {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.inProgressTTL = ttl
	t.evict()
	return t
}

// WithCloudStatusFetcher returns the tracker with a cloud status
// fetcher wired in. When set, Get will enrich the returned
// ReviewStatus with cloud liveness fields for any review that has
// been linked via AttachCloudSession. Builder-style so existing
// constructors stay source-compatible.
func (t *ReviewTracker) WithCloudStatusFetcher(f CloudStatusFetcher) *ReviewTracker {
	t.cloudFetcher = f
	return t
}

// AttachCloudSession links a cloud session ID to a local review. The
// gate (or whichever component starts the cloud session) should call
// this as soon as it knows the cloud session ID so the Get path can
// fetch liveness without making the gate plumb status through itself.
//
// No-op if the local sessionID is unknown (e.g. tracker already evicted
// the entry). Repeated calls overwrite the previous cloud session ID,
// which is fine — gates that retry create a new cloud session.
func (t *ReviewTracker) AttachCloudSession(localSessionID, cloudSessionID string) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if r, ok := t.reviews[localSessionID]; ok {
		r.cloudSessionID = cloudSessionID
	}
}

// SetMetadata attaches a tool-owned metadata side-channel to a tracked
// review session. The tracker is a pure pass-through: shape and
// semantics are defined by the caller (e.g. the code tool's
// daemon-CWD provenance envelope). Subsequent Get calls surface the
// map as ReviewStatus.Meta — JSON-tagged `_meta,omitempty` so a
// session that never calls SetMetadata serializes WITHOUT a `_meta`
// key (preserves the existing wire shape for designs/releases async
// callers).
//
// Last-write-wins: repeated calls overwrite the previous map. Pass nil
// to clear (the omitempty tag then drops the key on the wire).
//
// No-op if the local sessionID is unknown (matches AttachCloudSession's
// pattern); in practice SetMetadata is called immediately after Start
// in the same handler goroutine, so eviction between Start and
// SetMetadata is impossible (only completed sessions are evicted, and
// a just-Started session is in_progress).
//
// SetMetadata defensively copies the supplied map before storing it.
// The previous contract required callers to transfer ownership and never
// mutate the map post-call — a fragile invariant that the only existing
// caller happened to honour but that no compiler or test enforced. The
// defensive copy converts the constraint into a guarantee: callers can
// freely continue using their map after the SetMetadata call without
// risking silent corruption of the tracker's view (e.g. an agent reading
// daemon_cwd from an async review after the handler had cleared its own
// map for a follow-up request).
//
// Added to close the symmetric failure mode where the code-review SYNC
// path attached daemon-CWD provenance but the ASYNC path
// (sessionID -> tracker.Complete) did not, leaving agents that consumed
// async reviews without the stale-content self-diagnosis surface.
func (t *ReviewTracker) SetMetadata(sessionID string, meta map[string]any) {
	t.mu.Lock()
	defer t.mu.Unlock()

	r, ok := t.reviews[sessionID]
	if !ok {
		return
	}
	if meta == nil {
		// Explicit nil clears the field (preserves the omitempty
		// "drop _meta from the wire" semantics described above).
		r.metadata = nil
		return
	}
	// Defensive shallow-copy of the top-level map. Values are NOT
	// recursively copied — the tracker treats them as opaque payload
	// (typically primitives or short slices in the daemon-CWD envelope).
	// If a future caller starts storing a mutable nested map they should
	// shallow-clone it before passing the outer map in; the contract is
	// "tracker won't see a top-level key shift after SetMetadata
	// returns", not "tracker holds a deep snapshot".
	copied := make(map[string]any, len(meta))
	for k, v := range meta {
		copied[k] = v
	}
	r.metadata = copied
}

// Start creates a new review entry and returns its session ID.
func (t *ReviewTracker) Start(gateName string) string {
	t.mu.Lock()
	defer t.mu.Unlock()

	id := uuid.NewString()
	t.reviews[id] = &activeReview{
		sessionID: id,
		gateName:  gateName,
		startedAt: time.Now(),
	}
	t.order = append(t.order, id)
	t.evict()
	return id
}

// Append adds a progress message to a review. No-op if session unknown.
func (t *ReviewTracker) Append(sessionID, message string) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if r, ok := t.reviews[sessionID]; ok {
		r.messages = append(r.messages, message)
	}
}

// Complete marks a review as done with a result or error.
func (t *ReviewTracker) Complete(sessionID string, result any, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if r, ok := t.reviews[sessionID]; ok {
		r.done = true
		r.doneAt = time.Now()
		r.result = result
		r.err = err
	}
}

// Get returns the status of a review from the given cursor position.
//
// When the review has been linked to a cloud session via
// AttachCloudSession AND a CloudStatusFetcher is configured, the
// returned ReviewStatus is enriched with cloud-side liveness fields
// (LastProgressAt, NoProgressForSeconds, DiagnosticCode, DiagnosticMessage).
// A cloud fetch failure is non-fatal: the local status is returned as-is
// so a hung cloud status endpoint cannot break the local OODA loop.
func (t *ReviewTracker) Get(sessionID string, cursor int) (*ReviewStatus, error) {
	// Snapshot the local review and the fetcher under the lock, then
	// release the lock before doing any HTTP work. Holding the tracker
	// mutex during a network call would serialise every other tracker
	// operation behind a slow cloud — the very symptom we are trying
	// to expose, not reproduce.
	t.mu.Lock()
	t.evict()
	r, ok := t.reviews[sessionID]
	if !ok {
		t.mu.Unlock()
		// Wrap ErrUnknownReviewSession so HandleReviewStatus can fall
		// through to the cloud-backed forwarder via errors.Is. The
		// message format is preserved verbatim so existing string-
		// matching callers / log readers continue to work.
		return nil, fmt.Errorf("%w: %s", ErrUnknownReviewSession, sessionID)
	}

	if cursor < 0 {
		cursor = 0
	}
	if cursor > len(r.messages) {
		cursor = len(r.messages)
	}

	status := &ReviewStatus{
		SessionID:       sessionID,
		GateName:        r.gateName,
		Messages:        r.messages[cursor:],
		Cursor:          len(r.messages),
		Done:            r.done,
		Result:          r.result,
		CloudSessionID:  r.cloudSessionID,
		StartedAt:       r.startedAt,
		CleanupStrategy: t.cleanupStrategyLocked(),
		ReviewSource:    NormalizeReviewSource("", r.gateName),
		// Pass-through of the tool-owned metadata side channel. nil when
		// SetMetadata was never called (designs / releases async); JSON
		// omitempty strips the `_meta` key in that case so the wire shape
		// is unchanged for those tools.
		Meta: r.metadata,
	}
	if exp := t.expiryForLocked(r); !exp.IsZero() {
		status.ExpiresAt = &exp
	}
	if r.err != nil {
		status.Error = r.err.Error()
	}

	cloudSessionID := r.cloudSessionID
	fetcher := t.cloudFetcher
	t.mu.Unlock()

	// Cloud enrichment lives outside the lock and is purely additive.
	if cloudSessionID != "" && fetcher != nil {
		if snap, err := fetcher.Fetch(cloudSessionID); err == nil && snap != nil {
			status.LastProgressAt = snap.LastProgressAt
			if snap.LastProgressAt != nil {
				delta := int(time.Since(*snap.LastProgressAt) / time.Second)
				if delta < 0 {
					delta = 0
				}
				status.NoProgressForSeconds = &delta
			}
			if snap.DiagnosticCode != "" {
				status.DiagnosticCode = snap.DiagnosticCode
				status.DiagnosticMessage = snap.DiagnosticMessage
			}
		}
		// On error: leave cloud fields unset. The local status is the
		// load-bearing signal; cloud is purely diagnostic.
	}

	return status, nil
}

// List returns summaries of all tracked reviews.
func (t *ReviewTracker) List() []ReviewSummary {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.evict()

	summaries := make([]ReviewSummary, 0, len(t.order))
	for _, id := range t.order {
		if r, ok := t.reviews[id]; ok {
			summaries = append(summaries, ReviewSummary{
				SessionID: r.sessionID,
				GateName:  r.gateName,
				StartedAt: r.startedAt,
				Done:      r.done,
			})
		}
	}
	return summaries
}

// evict removes completed reviews that exceed TTL or when count exceeds maxSize.
// In-progress reviews are never evicted. Must be called with mu held.
func (t *ReviewTracker) evict() {
	now := time.Now()
	kept := make([]string, 0, len(t.order))

	for _, id := range t.order {
		r, ok := t.reviews[id]
		if !ok {
			continue
		}

		// Never evict in-progress reviews for max-size pressure, but do
		// expire them when an explicit orphan-session TTL is configured.
		if !r.done {
			if t.inProgressTTL > 0 && now.Sub(r.startedAt) > t.inProgressTTL {
				delete(t.reviews, id)
				continue
			}
			kept = append(kept, id)
			continue
		}

		// Evict if TTL expired.
		if now.Sub(r.doneAt) > t.ttl {
			delete(t.reviews, id)
			continue
		}

		kept = append(kept, id)
	}

	// Evict oldest completed entries if still over maxSize. Single O(N)
	// pass: walk kept in insertion order (oldest first) and mark the first
	// `excess` completed entries for eviction, then rebuild the slice once.
	// In-progress entries are never eligible, so if there aren't enough
	// completed entries to drop, kept can legitimately stay above maxSize
	// (identical to the previous "all remaining are in-progress" break).
	if excess := len(kept) - t.maxSize; excess > 0 {
		remaining := kept[:0:len(kept)] // rebuild in place; aliases kept's backing array
		for _, id := range kept {
			if excess > 0 {
				if r := t.reviews[id]; r != nil && r.done {
					delete(t.reviews, id)
					excess--
					continue
				}
			}
			remaining = append(remaining, id)
		}
		kept = remaining
	}

	t.order = kept
}

func (t *ReviewTracker) expiryForLocked(r *activeReview) time.Time {
	if r == nil {
		return time.Time{}
	}
	if r.done {
		if t.ttl <= 0 || r.doneAt.IsZero() {
			return time.Time{}
		}
		return r.doneAt.Add(t.ttl)
	}
	if t.inProgressTTL <= 0 {
		return time.Time{}
	}
	return r.startedAt.Add(t.inProgressTTL)
}

func (t *ReviewTracker) cleanupStrategyLocked() string {
	switch {
	case t.inProgressTTL > 0 && t.ttl > 0:
		return "lazy_status_or_start_cleanup_for_completed_and_orphaned_sessions"
	case t.inProgressTTL > 0:
		return "lazy_status_or_start_cleanup_for_orphaned_sessions"
	case t.ttl > 0:
		return "lazy_start_cleanup_for_completed_sessions"
	default:
		return ""
	}
}
