package executor

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// Retained native sessions live in <source>/.weft/run-sessions/<segment>. The
// segment is a locator only: the RunID stays the identity in admission, bindings,
// SQL and receipts, and the locator grants no authority.

func retainedSessionRefusal(cause error) error {
	if cause == nil {
		return fmt.Errorf("%w: unsafe retained session directory", ErrContinuityBindingMismatch)
	}
	return fmt.Errorf("%w: unsafe retained session directory: %w", ErrContinuityBindingMismatch, cause)
}

// RetainedSessionDirectory derives the one retained directory for a run (encoding
// version 1). A canonical lowercase UUID keeps its spelling, so every minted run's
// historical path is unchanged; any other opaque ID becomes "r-" plus the SHA-256
// of its exact bytes, a disjoint namespace no ID can pass through untouched. It
// performs no filesystem effects.
func RetainedSessionDirectory(source, runID string) (string, error) {
	if !filepath.IsAbs(source) || filepath.Clean(source) != source {
		return "", retainedSessionRefusal(nil)
	}
	if strings.TrimSpace(runID) == "" || !utf8.ValidString(runID) || strings.ContainsRune(runID, 0) {
		return "", retainedSessionRefusal(nil)
	}
	segment := runID
	if !canonicalLowerUUID(runID) {
		sum := sha256.Sum256([]byte(runID))
		segment = "r-" + hex.EncodeToString(sum[:])
	}
	// Either spelling is one segment of [0-9a-f-] or "r-" plus hex, so the join
	// cannot clean away, add or escape a component.
	return filepath.Join(source, ".weft", "run-sessions", segment), nil
}

// ValidateRetainedSessionDirectory is the pure check every consumer of a supplied
// locator uses: the directory must equal the derived one byte for byte. Being
// merely under source, or equal to a raw-ID join, is not enough.
func ValidateRetainedSessionDirectory(source, runID, directory string) error {
	expected, err := RetainedSessionDirectory(source, runID)
	if err != nil {
		return err
	}
	if directory != expected {
		return retainedSessionRefusal(nil)
	}
	return nil
}

func canonicalLowerUUID(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
		} else if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
