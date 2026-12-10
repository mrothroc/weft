package inputvalidator

import "strings"

// FieldHint describes a single field that was sanitised. It is used to build
// caller-facing guidance text after one or more StripFraming calls on the
// fields of a single create/update request.
type FieldHint struct {
	Field   string
	Trigger string
}

// FormatHint returns a short, single-line human-readable description of the
// stripped fields suitable for embedding in a guidance message. Returns an
// empty string when no hints are present.
func FormatHint(hints []FieldHint) string {
	if len(hints) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("Stripped embedded MCP tool-call framing from ")
	for i, h := range hints {
		if i > 0 {
			if i == len(hints)-1 {
				sb.WriteString(" and ")
			} else {
				sb.WriteString(", ")
			}
		}
		sb.WriteString(h.Field)
		if h.Trigger != "" {
			sb.WriteString(" (")
			sb.WriteString(h.Trigger)
			sb.WriteString(")")
		}
	}
	sb.WriteString(". The original sibling parameter that triggered the leak likely arrived empty — re-issue the call with that field populated if you need its content stored.")
	return sb.String()
}
