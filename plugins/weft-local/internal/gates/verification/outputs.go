package verification

import (
	"strings"
	"unicode/utf8"
)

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

// truncateOutput returns s within max bytes. Short output is returned
// unchanged. Long failing-test output keeps every `--- FAIL:` line and the
// output tail instead of only the head, so the failing test names and their
// final diagnostics survive truncation. The result never exceeds max bytes,
// including the truncation marker.
func truncateOutput(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	if evidence, ok := failureEvidence(s, max); ok {
		return evidence
	}
	const marker = "\n... (truncated)"
	if max <= len(marker) {
		return truncateUTF8Bytes(s, max)
	}
	return truncateUTF8Bytes(s, max-len(marker)) + marker
}

func failureEvidence(s string, max int) (string, bool) {
	var failures []string
	seen := make(map[string]struct{})
	for _, line := range strings.Split(s, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "--- FAIL:") {
			continue
		}
		if _, ok := seen[trimmed]; ok {
			continue
		}
		seen[trimmed] = struct{}{}
		failures = append(failures, trimmed)
	}
	if len(failures) == 0 {
		return "", false
	}
	const separator = "\n... (truncated)\n"
	block := strings.Join(failures, "\n")
	remaining := max - len(block) - len(separator)
	if remaining <= 0 {
		return "", false
	}
	tail := s[len(s)-remaining:]
	for len(tail) > 0 && !utf8.RuneStart(tail[0]) {
		tail = tail[1:]
	}
	return block + separator + tail, true
}

// truncateUTF8Bytes returns a prefix of s no longer than max bytes without
// splitting a UTF-8 rune.
func truncateUTF8Bytes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	end := max
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}
