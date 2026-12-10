// Package reviewbudget enforces an in-memory byte budget on the file content
// slurped into a single code-review request.
//
// Both code-review entry points read caller-supplied files from disk and hold
// their content in memory (sourcefile.File.Content is a Go string built from
// os.ReadFile, then copied again into the review payload shipped to the gate
// runner). An unbounded read lets a single malicious or accidental request
// that aggregates large in-root files spike the daemon RSS far beyond the
// on-disk file sizes — an in-root large-file DoS.
//
// This package owns ONLY the cap resolution and cumulative-byte arithmetic.
// The code/review handler keeps ownership of os.Stat / os.ReadFile, path
// confinement, and user-facing error wrapping — only the budget math is shared.
package reviewbudget

import (
	"fmt"
	"log/slog"
	"math"
	"os"
	"strconv"
	"strings"
)

// MaxReviewBytesTotal is the default cap on the cumulative size of file
// content slurped into a single code-review request. 50 MiB is well above the
// realistic "review a feature branch" size and well below the OOM threshold
// for the daemon container.
//
// Override at runtime by setting WEFT_REVIEW_MAX_BYTES to a positive integer
// (interpreted as a byte count). Zero or negative values are rejected; an
// unparseable value falls back to the default so a typo'd env var can never
// accidentally disable the guard.
const MaxReviewBytesTotal int64 = 50 * 1024 * 1024

// ReviewBytesCapEnv is the env var name callers set to override the in-memory
// review byte cap. Kept as a constant so tests and operator docs can reference
// it without re-typing the literal.
const ReviewBytesCapEnv = "WEFT_REVIEW_MAX_BYTES"

// EffectiveReviewBytesCap resolves the active cap: the env var override when
// present and valid, otherwise the compile-time default. Centralised so every
// caller shares one source of truth.
func EffectiveReviewBytesCap() int64 {
	if v := strings.TrimSpace(os.Getenv(ReviewBytesCapEnv)); v != "" {
		if parsed, err := strconv.ParseInt(v, 10, 64); err == nil && parsed > 0 {
			return parsed
		}
		// Bad value: log and fall back to the default rather than silently
		// disabling the guard. A typo'd env var must NOT remove the cap.
		slog.Warn("ignoring invalid WEFT_REVIEW_MAX_BYTES; falling back to default",
			"value", v,
			"default_bytes", MaxReviewBytesTotal)
	}
	return MaxReviewBytesTotal
}

// OverCapError is returned by Budget.PreCheck / Budget.Add when a file would
// push the cumulative review payload past the cap. Callers wrap it in their own
// user-facing error shape (a plain error in tools, a ProtocolError in the stub
// handler). The struct fields are exported so callers can render a consistent
// diagnostic without re-deriving the cap.
type OverCapError struct {
	// Cap is the active byte cap that was breached.
	Cap int64
	// Path is the caller-facing path that pushed the payload over the cap.
	Path string
	// Projected is the cumulative byte count after the offending file.
	Projected int64
}

func (e *OverCapError) Error() string {
	return fmt.Sprintf(
		"code review payload exceeds the %d-byte in-memory cap (cumulative bytes "+
			"after reading %s: %d). Aborting before any partial payload reaches "+
			"the gate runner. Trim the code_files list or raise the cap by "+
			"setting %s to a larger positive integer (bytes)",
		e.Cap, e.Path, e.Projected, ReviewBytesCapEnv)
}

// Budget accumulates the cumulative bytes admitted into a single review request
// and rejects once the cap is breached. Construct one per request with New.
//
// It is NOT safe for concurrent use; a single review request reads its files
// sequentially.
type Budget struct {
	cap  int64
	used int64
}

// New returns a Budget anchored to the currently-effective cap (env override or
// default). Resolving the cap once per request — rather than per file — means a
// concurrent env change cannot move the goalposts mid-request.
func New() *Budget {
	return &Budget{cap: EffectiveReviewBytesCap()}
}

// Cap reports the active byte cap for this budget.
func (b *Budget) Cap() int64 { return b.cap }

// PreCheck rejects, BEFORE any allocation, a regular file whose known on-disk
// size would push the cumulative payload past the cap. Call it after os.Stat
// and before os.ReadFile so a single huge file (e.g. a multi-GB binary
// fixture) cannot OOM the daemon before the cumulative guard triggers.
//
// displayPath is the caller-facing path used in the error message; it is
// decoupled from whatever path the caller actually Stat'd (the stub handler
// Stats the symlink-resolved path but reports the caller's cleaned path).
//
// PreCheck does NOT mutate the running total — the bytes are not yet committed.
// Call Add after the read to commit them.
//
// The cap comparison is done with subtraction (size > cap-used) rather than
// addition (used+size > cap) so a pathological stat-reported size near
// math.MaxInt64 cannot wrap the sum negative and slip past the guard.
func (b *Budget) PreCheck(displayPath string, size int64) error {
	if size <= 0 {
		return nil
	}
	if size > b.cap-b.used {
		return &OverCapError{Cap: b.cap, Path: displayPath, Projected: saturatingAdd(b.used, size)}
	}
	return nil
}

// Add commits n bytes (the actual length read) to the running total and
// re-checks the cap. The post-read re-check catches non-regular files whose
// size was unknown at Stat time (e.g. a /proc-style stream) and guards against
// TOCTOU growth between Stat and ReadFile.
//
// On breach it returns an OverCapError and does NOT commit the bytes, so the
// running total reflects only successfully-admitted files. Like PreCheck, the
// comparison uses subtraction to stay overflow-safe.
func (b *Budget) Add(displayPath string, n int) error {
	size := int64(n)
	if size > b.cap-b.used {
		return &OverCapError{Cap: b.cap, Path: displayPath, Projected: saturatingAdd(b.used, size)}
	}
	b.used += size
	return nil
}

// saturatingAdd returns a+b clamped to math.MaxInt64 instead of wrapping on
// overflow, so the Projected byte count reported in a diagnostic stays a
// meaningful (large) number rather than a wrapped-negative value. Both inputs
// are non-negative byte counts in practice.
func saturatingAdd(a, b int64) int64 {
	if b > math.MaxInt64-a {
		return math.MaxInt64
	}
	return a + b
}
