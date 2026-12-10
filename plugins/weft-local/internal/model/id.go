package model

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
)

// GenerateID returns a random 16-character hex string suitable for use as an entity ID.
// The ID is uniformly random with no embedded timestamp, so it is suitable as a
// globally unique key but not as a chronological or monotonic sort key. Callers
// needing chronological order must use a timestamp column with a stable tiebreak.
func GenerateID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generating ID: %w", err)
	}
	return hex.EncodeToString(b), nil
}
