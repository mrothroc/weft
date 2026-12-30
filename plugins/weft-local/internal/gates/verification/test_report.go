package verification

import (
	"fmt"
	"strings"
	"unicode/utf8"

	gate "wefthq.dev/weft/plugins/weft-local/internal/review"
)

// The key retains the complete diagnostic. Only the engine-facing text
// is shortened, after occurrence counts have been compared.
type testFailure struct {
	pkg, test, detail string
}

type testReport struct {
	packageFailures []failureLabel
	packages        map[string]struct{}
	failures        map[testFailure]int
	incomplete      bool
}

// Each stream has its own package boundaries. Only a completed FAIL summary
// supplies an import path. Never borrow the next stream's package name.
func goTestReport(stdout, stderr string) testReport {
	r := testReport{packages: make(map[string]struct{}), failures: make(map[testFailure]int)}
	for _, stream := range []string{stdout, stderr} {
		lines := strings.Split(strings.ReplaceAll(stream, "\r\n", "\n"), "\n")
		start := 0
		for i, line := range lines {
			status, summary, ok := strings.Cut(line, "\t")
			status = strings.TrimRight(status, " ")
			if !ok || (status != "FAIL" && status != "ok" && status != "?") {
				continue
			}
			fields := strings.Fields(summary)
			if status == "FAIL" && len(fields) == 3 {
				kind := strings.Join(fields[1:], " ")
				if kind == "[setup failed]" || kind == "[build failed]" {
					// Keep relative selectors for display only, never for base reruns.
					r.packageFailures = append(r.packageFailures, failureLabel{pkg: fields[0], kind: kind[1 : len(kind)-1]})
				}
			}
			if len(fields) < 2 || !isTestImportPath(fields[0]) {
				continue
			}
			pkg := fields[0]
			r.packages[pkg] = struct{}{}
			block := lines[start:i]
			if status == "FAIL" {
				r.addFailures(pkg, block, summary)
			} else if blockHasFailure(block, status == "ok") {
				r.incomplete = true
			}
			start = i + 1
		}
		tail := lines[start:]
		tailFailure := blockHasFailure(tail, false)
		if tailFailure || tailHasRun(tail) {
			r.incomplete = true
		}
		if tailFailure {
			// A wrapper may exit before Go prints its summary. Keep the
			// assertion available for revision, never as a rerun selector.
			r.addFailures("[unknown package]", tail, "missing package summary")
		}
	}
	return r
}

func isTestEvent(line string) bool {
	return strings.HasPrefix(line, "=== ") || strings.HasPrefix(line, "--- ")
}

func tailHasRun(lines []string) bool {
	for _, line := range lines {
		if strings.HasPrefix(line, "=== RUN") {
			return true
		}
	}
	return false
}

// A passing package can log failure markers emitted by a child process. Only a
// marker after the package's first test event and inside an ok summary is log
// output; markers before the event or under any other summary remain failures.
func blockHasFailure(lines []string, summaryOK bool) bool {
	started := false
	for _, line := range lines {
		if isTestEvent(line) {
			started = true
		}
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "--- FAIL:"):
			if summaryOK && started {
				continue
			}
			return true
		case strings.HasPrefix(line, "panic:"), strings.HasPrefix(line, "fatal error:"):
			return true
		}
	}
	return false
}

// Verbose Go output can switch between parallel tests and print a parent's
// FAIL before its children. Track each test's diagnostics until its terminal
// record, then discard them so repeated occurrences compare independently.
func (r *testReport) addFailures(pkg string, lines []string, summary string) {
	logs := make(map[string][]string)
	var failed []testFailure
	parents := make(map[string]bool)
	var active, panicLine string
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "=== RUN "), strings.HasPrefix(line, "=== CONT "), strings.HasPrefix(line, "=== NAME "):
			active = strings.TrimSpace(line[len("=== RUN "):])
			_, open := logs[active]
			if strings.HasPrefix(line, "=== RUN ") {
				if open {
					r.incomplete = true
				}
				logs[active] = nil
			} else if !open && active != "" {
				r.incomplete = true
			}
		case strings.HasPrefix(line, "=== PAUSE "):
			active = ""
		case strings.HasPrefix(trimmed, "--- FAIL: "), strings.HasPrefix(trimmed, "--- PASS: "), strings.HasPrefix(trimmed, "--- SKIP: "):
			name, suffix, _ := strings.Cut(trimmed[len("--- FAIL: "):], " ")
			if _, ok := logs[name]; !ok {
				r.incomplete = true
			}
			if suffix != "" && (!strings.HasPrefix(suffix, "(") || !strings.HasSuffix(suffix, "s)")) {
				// Unknown terminal text could itself be an error.
				logs[name] = append(logs[name], suffix)
				r.incomplete = true
			}
			if strings.HasPrefix(trimmed, "--- FAIL: ") {
				failed = append(failed, testFailure{pkg, name, strings.Join(logs[name], "\n")})
				for parent := name; strings.Contains(parent, "/"); {
					parent = parent[:strings.LastIndexByte(parent, '/')]
					parents[parent] = true
				}
			}
			delete(logs, name)
			active = ""
		case strings.HasPrefix(line, "panic:"), strings.HasPrefix(line, "fatal error:"):
			panicLine = line
			r.incomplete = true
		case active != "":
			logs[active] = append(logs[active], line)
		case strings.Contains(line, ".go:"), strings.HasPrefix(trimmed, "--- FAIL"):
			r.incomplete = true
		}
	}
	if len(logs) > 0 {
		r.incomplete = true
	}
	if len(failed) == 0 || strings.HasSuffix(summary, "[build failed]") || strings.HasSuffix(summary, "[setup failed]") {
		r.failures[testFailure{pkg: pkg, detail: summary + "\n" + panicLine}]++
		return
	}
	for i, f := range failed {
		if i == len(failed)-1 && panicLine != "" {
			f.detail += "\n" + panicLine
		}
		if parents[f.test] && f.detail == "" {
			continue
		}
		r.failures[f]++
	}
}

// A matching occurrence consumes one base failure. Empty diagnostics and
// package failures cannot establish that the same assertion failed.
func (candidate testReport) compare(base testReport, command string) ([]string, []gate.Finding, []failureLabel) {
	labels := candidate.packageFailures
	var unmatched []gate.Finding
	var shared []string
	for f, count := range candidate.failures {
		matches := 0
		if !candidate.incomplete && !base.incomplete && f.test != "" && strings.TrimSpace(f.detail) != "" {
			matches = min(count, base.failures[f])
		}
		for range matches {
			shared = append(shared, f.pkg+" "+f.test)
		}
		if count > matches && f.test != "" {
			name, _, _ := strings.Cut(f.test, "/")
			labels = append(labels, failureLabel{pkg: f.pkg, test: name, kind: "test failed"})
		}
		for range count - matches {
			unmatched = append(unmatched, f.finding(command))
		}
	}
	return shared, unmatched, labels
}

func (f testFailure) finding(command string) gate.Finding {
	detail := strings.TrimSpace(f.detail)
	if detail == "" {
		detail = "test failed without a diagnostic"
	}
	// Prefer the final source-located lines over verbose setup logging. Keep as
	// many as fit, because cleanup can log after the assertion that failed.
	if len(detail) > 2000 {
		lines := strings.Split(detail, "\n")
		kept := ""
		for i := len(lines) - 1; i >= 0; i-- {
			if !strings.Contains(lines[i], ".go:") && !strings.HasPrefix(lines[i], "panic:") {
				continue
			}
			tail := strings.Join(lines[i:], "\n")
			if kept != "" && len(tail) > 2000 {
				break
			}
			kept = tail
		}
		if kept != "" {
			detail = kept
		}
	}
	return gate.Finding{Severity: "CRITICAL", Category: "correctness", ActionClass: "AUTO_FIX", Recommendation: new(""),
		Message: fmt.Sprintf("%s %s:\n%s\n`%s` failed", f.pkg, f.test, boundedText(detail, 2000), boundedText(command, 300))}
}

func boundedText(s string, limit int) string {
	const marker = "... (truncated)"
	if len(s) <= limit {
		return s
	}
	end := limit - len(marker)
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end] + marker
}
