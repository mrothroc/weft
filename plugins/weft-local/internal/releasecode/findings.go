package releasecode

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/plugins/weft-local/internal/review"
)

type StoredFinding struct {
	review.Finding
	Ref string
}

// DecodeFindings derives references from the terminal row's stored objects.
func DecodeFindings(reviewID, findingsJSON string) ([]StoredFinding, error) {
	if strings.TrimSpace(reviewID) == "" {
		return nil, fmt.Errorf("missing review row identity")
	}
	raw := []byte(findingsJSON)
	if err := jsonstrict.Validate(raw, jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
		return nil, err
	}
	var objects []json.RawMessage
	if err := json.Unmarshal(raw, &objects); err != nil || objects == nil {
		return nil, fmt.Errorf("expected a findings array")
	}

	findings := make([]StoredFinding, 0, len(objects))
	for i, object := range objects {
		var finding review.Finding
		if err := json.Unmarshal(object, &finding); err != nil ||
			strings.TrimSpace(finding.Message) == "" || strings.TrimSpace(finding.Category) == "" {
			return nil, fmt.Errorf("finding %d must have a category and message", i+1)
		}
		severity := review.NormalizeSeverity(finding.Severity)
		if _, known := review.SeverityCostOf(severity); !known && severity != "WARNING" {
			return nil, fmt.Errorf("finding %d has unknown severity %q", i+1, finding.Severity)
		}
		ref, err := FindingRef(reviewID, i+1, object)
		if err != nil {
			return nil, err
		}
		findings = append(findings, StoredFinding{Finding: finding, Ref: ref})
	}
	return findings, nil
}

func FindingRef(reviewID string, index int, object json.RawMessage) (string, error) {
	var compact bytes.Buffer
	if err := json.Compact(&compact, object); err != nil {
		return "", fmt.Errorf("compact finding %d: %w", index, err)
	}
	return fmt.Sprintf("v1:%s:%d:%s", reviewID, index, Hash(compact.Bytes())), nil
}
