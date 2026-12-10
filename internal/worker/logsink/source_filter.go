package logsink

import "bytes"

// FilterSource preserves complete fenced lines; it never joins payload pieces.
// Legacy lines have unknown source and remain visible when no filter is used.
func FilterSource(data []byte, wanted string) []byte {
	if wanted == "" {
		return data
	}
	var out []byte
	for _, line := range bytes.SplitAfter(data, []byte{'\n'}) {
		source := "unknown"
		for _, candidate := range []string{"stdout", "stderr", "slog", "engine.stdout", "engine.stderr", "plugin", "crash", "diagnostic"} {
			if bytes.HasPrefix(line, []byte("["+candidate+"] | ")) {
				source = candidate
				break
			}
		}
		if source == wanted {
			out = append(out, line...)
		}
	}
	return out
}
