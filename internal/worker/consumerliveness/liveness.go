// Package consumerliveness evaluates project queue-consumer pulses.
package consumerliveness

import (
	"context"
	"time"

	"wefthq.dev/weft/internal/daemon/daemonproto"
)

// Client reads the newest pulse from the selected daemon provider.
type Client interface {
	LastConsumerPulse(ctx context.Context, projectRoot string) (daemonproto.WorkerLivenessResult, error)
	ProviderName() string
}

// DefaultStaleAfter is twice the default five-minute queue lease.
const DefaultStaleAfter = 10 * time.Minute

// PulseIsStale uses the default policy. A pulse exactly at the threshold is live.
func PulseIsStale(lastSeen, now time.Time) bool {
	return (Policy{}).IsStaleAt(lastSeen, now)
}

// Policy supplies the staleness threshold and clock. Its zero value is the production policy.
type Policy struct {
	// StaleAfter is how long a pulse stays evidence of a live consumer. Zero
	// means DefaultStaleAfter.
	StaleAfter time.Duration
	// Now supplies the clock the verdict is computed against. Nil means time.Now.
	Now func() time.Time
}

// EffectiveStaleAfter returns the threshold the policy computes with, applying
// the production default when the policy is the zero value.
func (p Policy) EffectiveStaleAfter() time.Duration {
	if p.StaleAfter > 0 {
		return p.StaleAfter
	}
	return DefaultStaleAfter
}

// NowTime returns the policy's clock reading, defaulting to time.Now.
func (p Policy) NowTime() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// IsStale reports whether a pulse is old enough that its producer must no
// longer be counted as a live consumer. A pulse exactly at the threshold is NOT
// stale (strict >), matching PulseIsStale and the conservative bias
// documented on DefaultStaleAfter.
func (p Policy) IsStale(lastSeen time.Time) bool {
	return p.IsStaleAt(lastSeen, p.NowTime())
}

// IsStaleAt is IsStale against a clock reading the caller already took, so a
// caller that also reports the pulse's age computes both from ONE instant.
func (p Policy) IsStaleAt(lastSeen, now time.Time) bool {
	return now.Sub(lastSeen) > p.EffectiveStaleAfter()
}

// Report is the queue-consumer observation rendered by CLI and MCP.
type Report struct {
	// ProjectRoot is the resolved dispatch root — the same root redispatch uses.
	// No caller-supplied project_root is honored, so the read cannot be pointed
	// at a different project than the gate.
	ProjectRoot string `json:"project_root"`
	// State is the verdict, in four closed values (see the State* constants).
	State string `json:"state"`
	// DispatchAdmitted is true only for a live pulse: it states the gate outcome
	// in the gate's own vocabulary, so a reader need not infer it from State.
	DispatchAdmitted bool `json:"dispatch_admitted"`
	// WorkerID is the LAST pulser's worker id (a worker id, not a PID). Omitted
	// when no row was read.
	WorkerID string `json:"worker_id,omitempty"`
	// LastSeen is the pulse time. Omitted when no row was read.
	LastSeen *time.Time `json:"last_seen,omitempty"`
	// AgeSeconds is now - last_seen. Omitted when no row was read.
	AgeSeconds *float64 `json:"age_seconds,omitempty"`
	// StaleAfterSeconds is the threshold the verdict was computed with, echoed so
	// the document is self-describing. A number rather than a duration string, so
	// a sub-second test policy round-trips.
	StaleAfterSeconds float64 `json:"stale_after_seconds"`
	// Provider names the liveness provider, or "none configured" when no client
	// is wired.
	Provider string `json:"provider"`
	// Detail is the same string the gate would print for this outcome, so the two
	// surfaces are one answer in two renderings and the cause stays visible.
	// Empty (omitted) for a live pulse.
	Detail string `json:"detail,omitempty"`
}

// The states distinguish a provider reporting no pulse from failure to obtain evidence.
const (
	StateLive        = "live"
	StateStale       = "stale"
	StateAbsent      = "absent"
	StateUnavailable = "unavailable"
)
