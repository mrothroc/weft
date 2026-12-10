package review

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"wefthq.dev/weft/core/jsonstrict"

	"wefthq.dev/weft/core/timefmt"
)

// StructuralDesignReceipt binds a structural run to the exact stored design.
// The receipt is evidence of mechanical completion, never content approval.
type StructuralDesignReceipt struct {
	Kind            string `json:"kind"`
	Version         int    `json:"version"`
	DesignID        string `json:"design_id"`
	DesignUpdatedAt string `json:"design_updated_at"`
	ContentSHA      string `json:"content_sha"`
	*StructuralDesignReviewResult
}

func DesignContentSHA(content string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
}

// DecodeStructuralDesignReceipt uses the same structural DTO decoder as the
// recorder. Negative/incomplete receipts remain readable, but cannot qualify.
func DecodeStructuralDesignReceipt(evidence string) (*StructuralDesignReceipt, error) {
	var receipt StructuralDesignReceipt
	if err := jsonstrict.Decode([]byte(evidence), &receipt); err != nil {
		return nil, fmt.Errorf("decoding structural design receipt: %w", err)
	}
	if receipt.Kind != "design_structural_review" || receipt.Version != 1 || strings.TrimSpace(receipt.DesignID) == "" {
		return nil, fmt.Errorf("invalid structural design receipt identity/version")
	}
	hash, err := hex.DecodeString(receipt.ContentSHA)
	if err != nil || len(hash) != sha256.Size || strings.ToLower(receipt.ContentSHA) != receipt.ContentSHA {
		return nil, fmt.Errorf("invalid structural design receipt SHA-256")
	}
	stamp, err := timefmt.Parse(receipt.DesignUpdatedAt)
	if err != nil || timefmt.Format(stamp) != receipt.DesignUpdatedAt {
		return nil, fmt.Errorf("invalid structural design receipt timestamp")
	}
	result, err := validateStructuralDesignResult(receipt.StructuralDesignReviewResult, []byte(evidence))
	if err != nil {
		return nil, err
	}
	receipt.StructuralDesignReviewResult = result
	return &receipt, nil
}

func (r *StructuralDesignReceipt) RequirePass() error {
	if r == nil || r.StructuralDesignReviewResult == nil || r.Disposition != StructuralPreconditionPassed || r.UnableToEvaluate {
		return fmt.Errorf("structural precondition did not pass")
	}
	for _, finding := range r.Findings {
		switch NormalizeSeverity(finding.Severity) {
		case "INFO", "LOW", "SUGGESTION":
		default:
			return fmt.Errorf("structural precondition has blocking or unknown findings")
		}
	}
	return nil
}
