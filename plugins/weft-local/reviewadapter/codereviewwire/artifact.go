package codereview

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// Artifact carries the canonical code-review payload. The host embeds its
// JSON in the routing envelope, and the provider fingerprints those bytes.
type Artifact struct {
	// Bytes is a nonempty JSON object built by MarshalInline or MarshalSlim.
	Bytes json.RawMessage
}

// MarshalJSON exposes only the artifact. Routing metadata belongs to the host.
func (a Artifact) MarshalJSON() ([]byte, error) {
	body := bytes.TrimSpace(a.Bytes)
	if len(body) == 0 || body[0] != '{' || !json.Valid(body) {
		return nil, fmt.Errorf("code review artifact requires a JSON object")
	}
	return a.Bytes, nil
}

// NewArtifactFromFiles builds the canonical Artifact for an INLINE code
// review submission. Mirrors MarshalInline's contract — primaryPath MUST be
// a key in files; both project/release IDs are optional.
//
// This is the canonical entry point for routing layer code that has a
// codegate.CodeInput-like shape (a Files slice + scalars). Callers convert
// the slice to a map[string]string before calling here so the wire shape
// matches the cloud's pkg/review/wireshape.CodeReviewInline output exactly.
func NewArtifactFromFiles(files map[string]string, primaryPath, guidance, projectID, releaseID string) (Artifact, error) {
	body, err := MarshalInline(files, primaryPath, guidance, projectID, releaseID)
	if err != nil {
		return Artifact{}, fmt.Errorf("NewArtifactFromFiles: %w", err)
	}
	return Artifact{Bytes: body}, nil
}
