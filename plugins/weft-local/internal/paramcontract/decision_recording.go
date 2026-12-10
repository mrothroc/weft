package paramcontract

import (
	"embed"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"sync"

	"wefthq.dev/weft/core/jsonstrict"
)

// consumed.json keeps the pattern valid before the decision policy is generated.
//
//go:embed *.json
var decisionPolicyFiles embed.FS

type DecisionRecording struct {
	Required []string            `json:"required"`
	Enums    map[string][]string `json:"enums"`
}

// RecordingPolicy loads the embedded decision policy on first use. Callers
// treat the returned policy as read-only.
var RecordingPolicy = sync.OnceValues(func() (DecisionRecording, error) {
	return readDecisionRecording(decisionPolicyFiles)
})

func readDecisionRecording(files fs.FS) (DecisionRecording, error) {
	const name = "decision_recording.json"
	data, err := fs.ReadFile(files, name)
	if err != nil {
		return DecisionRecording{}, err
	}
	var policy DecisionRecording
	if err := jsonstrict.Decode(data, &policy); err != nil {
		return DecisionRecording{}, fmt.Errorf("%s: %w", name, err)
	}
	if len(policy.Required) == 0 {
		return DecisionRecording{}, fmt.Errorf("%s: no required payload fields", name)
	}
	if policy.Enums == nil {
		return DecisionRecording{}, fmt.Errorf("%s: no enums object", name)
	}
	for _, field := range policy.Required {
		if IsBlank(field) || field == "action" {
			return DecisionRecording{}, fmt.Errorf("%s: invalid required payload field %q", name, field)
		}
	}
	for field, values := range policy.Enums {
		if IsBlank(field) || len(values) == 0 {
			return DecisionRecording{}, fmt.Errorf("%s: empty enum for %q", name, field)
		}
		for _, value := range values {
			if IsBlank(value) {
				return DecisionRecording{}, fmt.Errorf("%s: blank enum value for %q", name, field)
			}
		}
	}
	return policy, nil
}

func DecisionEnumContains(field, value string) bool {
	policy, err := RecordingPolicy()
	return err == nil && slices.Contains(policy.Enums[field], value)
}

// IsBlank is shared by schema dispatch and typed recording admission.
func IsBlank(value string) bool {
	return strings.TrimSpace(value) == ""
}
