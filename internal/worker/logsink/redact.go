package logsink

import (
	"sort"
	"strings"

	"wefthq.dev/weft/internal/redaction"
)

// redactionMarker replaces every secret the redactor recognizes.
const redactionMarker = redaction.Marker

// Exact inherited values use the shared credential inventory, including worker
// registration and lease-root authority. Pattern masks are planned on original bytes in the shared package.
var secretEnvKeys = redaction.EnvKeys()

// Redactor removes secrets from log lines. It combines exact-value redaction
// (the strongest guarantee for known credential material) with token-shaped
// pattern redaction. It is stateful across lines for PEM-block masking, so a
// single Redactor must be used by a single Sink (Sink serializes calls under its
// mutex). The zero value is not usable; construct with NewRedactor/DefaultRedactor.
type Redactor struct {
	admissionErr error
	inherited    bool
	issued       *redaction.Matcher
	// exact holds secret literal values, sorted longest-first so a token that is
	// a substring of a longer secret does not pre-empt the longer replacement.
	exact   []string
	matcher *redaction.Matcher
	// seen de-dupes AddSecret calls.
	seen map[string]struct{}
	// dirty marks exact as needing a re-sort; sorting is deferred until the next
	// Redact/SafeSplit so a bulk AddSecret run (e.g. DefaultRedactor) sorts once.
	dirty bool
	// policy retains PEM context across Redact calls.
	policy redaction.PatternPolicy
}

// NewRedactor builds a redactor that redacts the given exact secret values plus
// the built-in token-shaped patterns.
func NewRedactor(exactSecrets []string) *Redactor {
	r := &Redactor{seen: make(map[string]struct{})}
	for _, s := range exactSecrets {
		if err := r.AddSecret(s); err != nil {
			r.admissionErr = err
		}
	}
	return r
}

// DefaultRedactor derives its exact secrets from the given environment: for each
// known secret env key it registers the raw value, and if the value JSON-decodes
// into a worker credential it additionally registers the access and refresh
// tokens (so a worker that prints only the access_token is still redacted).
func DefaultRedactor(env []string) *Redactor {
	r := NewRedactor(redaction.EnvValues(env))
	r.inherited = true
	return r
}

// AddSecret registers an additional exact secret value (e.g. a credential token
// loaded from the keychain rather than the environment). Unsafe values produce
// a typed refusal; Open checks AdmissionError before any filesystem effect.
func (r *Redactor) AddSecret(value string) error {
	if err := redaction.ValidateSecret(value); err != nil {
		r.admissionErr = err
		return err
	}
	if r.seen == nil {
		r.seen = make(map[string]struct{})
	}
	if _, ok := r.seen[value]; ok {
		return nil
	}
	r.seen[value] = struct{}{}
	r.exact = append(r.exact, value)
	r.dirty = true
	return nil
}

// ensureSorted sorts the exact secrets longest-first (so a token that is a
// substring of a longer secret cannot pre-empt the longer replacement). Deferred
// from AddSecret so a bulk load sorts once, not once per secret.
func (r *Redactor) ensureSorted() {
	if r.inherited && r.issued != redaction.Issued.Matcher() {
		r.issued = redaction.Issued.Matcher()
		r.dirty = true
	}
	if !r.dirty {
		return
	}
	sort.Slice(r.exact, func(i, j int) bool {
		if len(r.exact[i]) == len(r.exact[j]) {
			return r.exact[i] < r.exact[j]
		}
		return len(r.exact[i]) > len(r.exact[j])
	})
	r.dirty = false
	values := append([]string(nil), r.exact...)
	if r.inherited {
		values = append(values, redaction.Issued.Values()...)
	}
	r.matcher = redaction.New(values...)
}

// Redact returns line with every recognized secret replaced by redactionMarker.
// It is stateful: a line opening a PEM block puts the redactor into block mode so
// subsequent lines are fully masked until the closing marker.
func (r *Redactor) Redact(line string) string {
	r.ensureSorted()
	stream := redaction.NewStreamWithOptions(r.matcher, redaction.StreamOptions{Patterns: true})
	stream.UsePatternPolicy(&r.policy)
	return strings.Join(append(stream.Push(line), stream.Finish()...), "")
}

// SafeSplit returns a byte offset <= cut at which buf may be split without
// slicing through any known exact secret. If an exact secret value occupies a
// range that straddles cut, the returned offset is moved back to that secret's
// start (the earliest such start), so the prefix buf[:offset] contains no
// partial exact secret and can be redacted on its own. Pattern-based matches are
// best-effort at this boundary (documented on the Sink force-flush path); the
// exact-value pass is what protects real credential material.
//
// cut is clamped to [0, len(buf)]. Because the caller keeps a carry far larger
// than any exact secret, the returned offset stays well above zero, so the sink
// always makes forward progress.
func (r *Redactor) SafeSplit(buf []byte, cut int) int {
	r.ensureSorted()
	if cut <= 0 {
		return 0
	}
	if cut > len(buf) {
		cut = len(buf)
	}
	// Compute the union of exact-secret intervals over the whole buffer once,
	// then back up to the start of whichever merged interval strictly contains
	// cut. A merged interval can be longer than any single secret (a chain of
	// overlapping/touching occurrences), so the search must see the whole chain.
	best := cut
	for _, iv := range r.exactSecretIntervals(buf) {
		if iv[0] < best && best < iv[1] {
			best = iv[0]
		}
	}
	if best < 0 {
		return 0
	}
	return best
}

// exactSecretIntervals returns the union of all occurrences of every configured
// exact secret in buf, as half-open [start,end) intervals sorted by start and
// merged so that overlapping or touching intervals share one range. Occurrences
// are located at every byte offset (advance by one after each match) so
// overlapping occurrences of the same secret are all included. It is the single
// matching implementation shared by Redact and SafeSplit.
func (r *Redactor) exactSecretIntervals(buf []byte) [][2]int {
	if r.matcher == nil {
		return nil
	}
	return r.matcher.Intervals(buf)
}

// AdmissionError must be checked before a sink has any filesystem effect.
func (r *Redactor) AdmissionError() error { return r.admissionErr }
