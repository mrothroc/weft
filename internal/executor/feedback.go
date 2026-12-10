package executor

import (
	"encoding/json"
	"fmt"
)

// DecodeFeedbackContext lifts the runner's common feedback fields across a
// hydration boundary. Absent fields preserve the embedded quest; malformed
// supplied values are errors rather than silently discarded feedback.
func DecodeFeedbackContext(context map[string]any, quest *Quest) error {
	for _, field := range []struct {
		name   string
		target any
	}{
		{"revision", &quest.Revision}, {"resume_decisions", &quest.ResumeDecisions},
	} {
		value, present := context[field.name]
		if !present || value == nil {
			continue
		}
		var raw []byte
		var err error
		switch v := value.(type) {
		case json.RawMessage:
			raw = v
		case []byte:
			raw = v
		case string:
			raw = []byte(v)
		default:
			raw, err = json.Marshal(value)
		}
		if err == nil {
			err = json.Unmarshal(raw, field.target)
		}
		if err != nil {
			return fmt.Errorf("decode %s: %w", field.name, err)
		}
	}
	return nil
}
