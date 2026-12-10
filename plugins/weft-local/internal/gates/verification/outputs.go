package verification

import "strings"

// combineOutputs joins stderr (with a marker) and stdout into a single
// log for classification and reporting. stderr is rendered first so
// downstream readers see toolchain notices (`go: downloading ...`,
// deprecation warnings) above the test output — matching the
// chronological order in which `go test` typically writes them.
//
// If either stream is empty, the corresponding section (and its marker)
// is omitted to keep the message tight.
func combineOutputs(stdout, stderr string) string {
	stderr = strings.TrimRight(stderr, "\n")
	stdout = strings.TrimRight(stdout, "\n")
	switch {
	case stderr == "" && stdout == "":
		return ""
	case stderr == "":
		return stdout
	case stdout == "":
		return stderr
	default:
		var sb strings.Builder
		sb.WriteString("--- stderr ---\n")
		sb.WriteString(stderr)
		sb.WriteString("\n--- stdout ---\n")
		sb.WriteString(stdout)
		return sb.String()
	}
}

// truncateOutput returns s capped at max characters with a trailing
// `... (truncated)` marker when truncation occurred. Returns s
// unchanged when len(s) <= max.
func truncateOutput(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "\n... (truncated)"
}
