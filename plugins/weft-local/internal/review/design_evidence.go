package review

import (
	"encoding/json"
	"fmt"
	"strings"
	"wefthq.dev/weft/core/jsonstrict"
)

// DesignEvidenceError distinguishes invalid persisted evidence from missing rows.
type DesignEvidenceError struct{ Err error }

func (e *DesignEvidenceError) Error() string {
	return fmt.Sprintf("invalid design evidence: %v", e.Err)
}
func (e *DesignEvidenceError) Unwrap() error { return e.Err }

// DecodeDesignEvidenceKind classifies only a validated original object. The
// remaining keys belong to the complete decoder selected by this exact marker.
func DecodeDesignEvidenceKind(evidence string) (string, error) {
	raw := []byte(evidence)
	if err := jsonstrict.Validate(raw, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
		return "", err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return "", fmt.Errorf("review evidence must be a JSON object")
	}
	for key := range fields {
		if key != "kind" && strings.EqualFold(key, "kind") {
			return "", &jsonstrict.Error{Rule: "field_case", Path: "$.kind"}
		}
	}
	var kind string
	if value, ok := fields["kind"]; ok {
		if string(value) == "null" || json.Unmarshal(value, &kind) != nil {
			return "", fmt.Errorf("review evidence kind must be a string")
		}
	}
	return kind, nil
}
