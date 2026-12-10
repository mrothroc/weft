package redaction

import (
	"bytes"
	"path"
	"strings"
)

// Path options are explicit project-root capabilities, never inferred from a
// command, environment, current directory, or diagnostic being sanitized.
type diagnosticPaths struct {
	roots   []string
	aliases bool
	cache   bool
}

type diagnosticPathSpan struct {
	start, end int
	aliasEnd   int
}

func cleanDiagnosticPath(value string) string {
	value = strings.ReplaceAll(value, `\`, "/")
	return path.Clean(value)
}

func trustedDiagnosticRoots(roots []string) []string {
	var trusted []string
	for _, root := range roots {
		clean := cleanDiagnosticPath(root)
		if !absoluteDiagnosticPath(root) || clean != strings.ReplaceAll(root, `\`, "/") || clean == "/" || strings.HasSuffix(clean, ":") || strings.HasSuffix(clean, ":/") || strings.HasPrefix(clean, "//") {
			continue
		}
		trusted = append(trusted, clean)
	}
	return trusted
}

func absoluteDiagnosticPath(value string) bool {
	return strings.HasPrefix(value, "/") || strings.HasPrefix(value, `\\`) ||
		(len(value) >= 3 && ((value[0] >= 'a' && value[0] <= 'z') || (value[0] >= 'A' && value[0] <= 'Z')) && value[1] == ':' && (value[2] == '/' || value[2] == '\\'))
}

func pathFieldBoundary(c byte) bool {
	return c <= ' ' || strings.ContainsRune("\"'<>(),;", rune(c))
}

func diagnosticFilenameStart(raw []byte) bool {
	return absoluteDiagnosticPath(string(raw[:min(len(raw), 3)])) ||
		bytes.HasPrefix(raw, []byte("<root>")) ||
		(len(raw) >= 6 && bytes.EqualFold(raw[:6], []byte("file:/")))
}

func diagnosticFilenameField(prefix []byte) bool {
	if bytes.HasSuffix(prefix, []byte(" in file ")) || bytes.HasSuffix(prefix, []byte("config file ")) {
		return true
	}
	// Older config diagnostics put the line number between "file" and "in".
	line := prefix[bytes.LastIndexByte(prefix, '\n')+1:]
	const heading = "bad config file line "
	start := bytes.LastIndex(line, []byte(heading))
	if start < 0 || !bytes.HasSuffix(line, []byte(" in ")) {
		return false
	}
	number := line[start+len(heading) : len(line)-len(" in ")]
	return len(number) > 0 && len(number) <= 10 && len(bytes.Trim(number, "0123456789")) == 0
}

// A numbered annotation is a boundary only at the end of its number token;
// filename components such as "line 7.gitconfig" stay conservatively masked.
func diagnosticLineAnnotation(raw []byte) bool {
	if !bytes.HasPrefix(raw, []byte("line ")) {
		return false
	}
	number := raw[len("line "):]
	n := 0
	for n < len(number) && n < 10 && number[n] >= '0' && number[n] <= '9' {
		n++
	}
	return n > 0 && (n == len(number) || pathFieldBoundary(number[n]) || number[n] == ':')
}

func diagnosticFilenameTerminator(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	if raw[0] == '\r' || raw[0] == '\n' || raw[0] == ';' {
		return true
	}
	if (raw[0] == ':' || raw[0] == ',') && len(raw) > 1 && (raw[1] == ' ' || raw[1] == '\t') {
		return true
	}
	return (raw[0] == ' ' && diagnosticLineAnnotation(raw[1:])) ||
		(bytes.HasPrefix(raw, []byte(" at ")) && diagnosticLineAnnotation(raw[len(" at "):]))
}

// spans examines original fields. Network resources are not local paths; file
// URLs and remote rooted scp operands have no trusted local-root exception.
func (p diagnosticPaths) spans(raw []byte, final bool) []diagnosticPathSpan {
	var spans []diagnosticPathSpan
	for i := 0; i < len(raw); {
		if raw[i] <= ' ' || strings.ContainsRune("(),;", rune(raw[i])) {
			i++
			continue
		}
		start := i
		quote := byte(0)
		escapedQuote := raw[i] == '\\' && i+1 < len(raw) && (raw[i+1] == '\'' || raw[i+1] == '"')
		if escapedQuote {
			quote = raw[i+1]
			i += 2
		} else if raw[i] == '\'' || raw[i] == '"' {
			quote = raw[i]
			i++
		}
		valueStart := i
		filenameField := quote == 0 && diagnosticFilenameStart(raw[valueStart:]) && diagnosticFilenameField(raw[:start])
		for i < len(raw) {
			if quote != 0 {
				if raw[i] == quote && (escapedQuote || i == valueStart || raw[i-1] != '\\') {
					break
				}
			} else if filenameField {
				if diagnosticFilenameTerminator(raw[i:]) {
					break
				}
			} else if pathFieldBoundary(raw[i]) && raw[i] != '<' && raw[i] != '>' {
				break
			}
			i++
		}
		end := i
		if escapedQuote && end < len(raw) && end > valueStart && raw[end-1] == '\\' {
			end--
		}
		if i < len(raw) && quote != 0 {
			i++
		}
		value := string(raw[valueStart:end])
		complete := i < len(raw) || final || (quote != 0 && end < len(raw))
		if quote != 0 && end == len(raw) {
			complete = false
		}
		if value == "" {
			if i == start {
				i++
			}
			continue
		}
		// Config labels such as file=/abs/path preserve the independent label.
		if at := strings.IndexByte(value, '='); at >= 0 && !absoluteDiagnosticPath(value[:at]) && !strings.ContainsAny(value[:at], "/\\") && absoluteDiagnosticPath(value[at+1:]) {
			valueStart += at + 1
			value = value[at+1:]
		}
		isAlias := strings.HasPrefix(value, "<root>")
		if isAlias && !p.cache {
			continue
		}
		foreignOnly := false
		if at := strings.Index(value, "://"); at >= 0 {
			if !strings.EqualFold(value[:at], "file") {
				continue
			}
			foreignOnly = true
		} else if strings.HasPrefix(strings.ToLower(value), "file:/") {
			foreignOnly = true
		} else if at := strings.Index(value, ":/"); at >= 0 && !absoluteDiagnosticPath(value) {
			valueStart += at + 1
			value = value[at+1:]
			foreignOnly = true
		}
		if !absoluteDiagnosticPath(value) && !foreignOnly && !isAlias {
			continue
		}
		span := diagnosticPathSpan{start: valueStart, end: end}
		// Preserve independently delimited source line numbers.
		if colon := strings.LastIndexByte(value, ':'); colon > 2 {
			digits := value[colon+1:]
			if digits != "" && strings.Trim(digits, "0123456789") == "" {
				span.end -= len(value) - colon
				value = value[:colon]
			}
		}
		canonicalSpelling := strings.ReplaceAll(value, `\`, "/")
		drivePath := len(value) >= 3 && value[1] == ':' && absoluteDiagnosticPath(value)
		if !p.cache && !foreignOnly && complete && !strings.ContainsAny(value, "%\"'<>") && (drivePath || !strings.Contains(value, `\`)) {
			clean := cleanDiagnosticPath(value)
			for _, root := range p.roots {
				if clean == root || strings.HasPrefix(clean, root+"/") {
					// Alias only a literal canonical prefix, never an ambiguous
					// encoding or an escape normalized back into the root.
					if clean != canonicalSpelling {
						break
					}
					if p.aliases {
						span.aliasEnd = valueStart + len(root)
					} else {
						span.end = span.start
					}
					break
				}
			}
		}
		if span.end > span.start {
			spans = append(spans, span)
		}
	}
	return spans
}
