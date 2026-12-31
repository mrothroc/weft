package verification

import (
	"encoding/json"
	"os"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"

	"wefthq.dev/weft/core/result"
	"wefthq.dev/weft/internal/redaction"
)

// A wrapper may explain an already rejected command. Ignore ambiguous
// records and never interpret unmarked stderr as public text.
func lintPrecheck(stderr string) ([]string, bool) {
	const prefix = "WEFT_GO_TEST_PRECHECK/"
	const header = prefix + "v1 lint "
	var lines []string
	for line := range strings.SplitAfterSeq(stderr, "\n") {
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		if lines != nil || !strings.HasSuffix(line, "\n") {
			return nil, false
		}
		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		payload, ok := strings.CutPrefix(line, header)
		if !ok || len(line) > 16<<10 || !utf8.ValidString(line) {
			return nil, false
		}
		var entries []*string
		if json.Unmarshal([]byte(payload), &entries) != nil || entries == nil || len(entries) > 8 {
			return nil, false
		}
		lines = make([]string, len(entries))
		for i, s := range entries {
			if s == nil {
				return nil, false
			}
			lines[i] = *s
		}
	}
	return lines, lines != nil
}

// Admit a rule, a checkout-relative file and optional measurements.
// The wrapper owns the meanings of the labels and units.
const measurement = `(?:[0-9]+ [a-zA-Z]{1,32}|[a-zA-Z]{1,32} [0-9]+)`

var lintDetail = regexp.MustCompile(`^([A-Z][A-Z0-9_]{0,63}): ([\pL\pN._/-]+)(?: \((` + measurement + `(?:, ` + measurement + `)*)\))?$`)

func lintDiagnostic(dir string, env []string, lines []string) string {
	const fallback = "repository lint failed"
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fallback
	}
	defer func() { _ = root.Close() }()
	names := publicNames{env: append(os.Environ(), env...)}
	for _, line := range lines {
		if !names.safe(line) || redaction.SanitizeDiagnostic(line) != line {
			continue
		}
		fields := lintDetail.FindStringSubmatch(line)
		if fields == nil {
			continue
		}
		file := fields[2]
		if !names.safe(fields[1]) || !names.safe(file) || !names.safe(strings.TrimSuffix(path.Base(file), path.Ext(file))) || !safeMeasurements(&names, fields[3]) {
			continue
		}
		if path.IsAbs(file) || path.Clean(file) != file || file == ".." || strings.HasPrefix(file, "../") {
			continue
		}
		info, err := root.Lstat(file)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		text := boundedText(fallback+": "+line, result.MaxDiagnosticBytes)
		if result.ValidRejectionDiagnostic(text) {
			return text
		}
	}
	return fallback
}

func safeMeasurements(names *publicNames, measurements string) bool {
	for word := range strings.FieldsSeq(measurements) {
		if !names.safe(strings.TrimSuffix(word, ",")) {
			return false
		}
	}
	return true
}
