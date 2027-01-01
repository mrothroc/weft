package executor

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	StageInputKey            = "weft.stage_input.v1"
	StageInputHandler        = "stage.input.v1"
	StageInputAbsent         = "absent-v1"
	MaxStageInstructionBytes = 1024
)

// StageInput selects a provider-owned read on a fresh work stage. A reference
// in the frozen quest constrains the read but never authorizes it.
type StageInput struct {
	Stage              string `json:"stage"`
	Action             string `json:"action"`
	SourceHandler      string `json:"source_handler"`
	SupersededExtraKey string `json:"superseded_extra_key"`
	StoredRef          string `json:"stored_ref,omitempty"`
	Revision           string `json:"revision,omitempty"`
}

// StageInputFile constructs the canonical pathless text file on both sides.
func StageInputFile(name, text string) (ArtifactFile, error) {
	limit := MaxArtifactBytes
	switch name {
	case "instruction":
		limit = MaxStageInstructionBytes
	case "body":
	default:
		return ArtifactFile{}, ArtifactFailure("ARTIFACT_MALFORMED", nil)
	}
	if len(text) > limit {
		return ArtifactFile{}, ArtifactFailure("ARTIFACT_TOO_LARGE", nil)
	}
	if !utf8.ValidString(text) || strings.TrimSpace(text) == "" || strings.ContainsRune(text, 0) {
		return ArtifactFile{}, ArtifactFailure("ARTIFACT_MALFORMED", nil)
	}
	b := []byte(text)
	return ArtifactFile{Name: name, Content: b, Digest: fmt.Sprintf("%x", sha256.Sum256(b))}, nil
}
