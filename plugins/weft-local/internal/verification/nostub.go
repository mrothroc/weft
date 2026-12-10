package verification

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var (
	todoPatternRe  = regexp.MustCompile(`(?i)//\s*TODO:?\s+implement`)
	panicNotImplRe = regexp.MustCompile(`panic\(\s*"not implemented"\s*\)`)
	todoCommentRe  = regexp.MustCompile(`(?i)//\s*TODO:`)
)

// CheckNoStub verifies that a file does not contain stub/placeholder patterns.
func CheckNoStub(_ context.Context, check NoStubCheck, workDir string) Evidence {
	start := time.Now()

	if check.File == "" {
		return Evidence{
			CheckType:   "no-stub",
			Description: check.Description,
			Passed:      true, // no file specified, advisory only
			Duration:    time.Since(start),
		}
	}

	target := check.File
	if !filepath.IsAbs(target) {
		target = filepath.Join(workDir, target)
	}

	data, err := os.ReadFile(target)
	if err != nil {
		return Evidence{
			CheckType:   "no-stub",
			Description: check.Description,
			Passed:      false,
			Stderr:      fmt.Sprintf("file not found: %s", check.File),
			Duration:    time.Since(start),
		}
	}

	content := string(data)
	var issues []string

	// Check for specific pattern if provided.
	if check.Pattern != "" {
		if strings.Contains(strings.ToUpper(check.Pattern), "TODO") {
			if todoCommentRe.MatchString(content) {
				issues = append(issues, "found TODO comment")
			}
		} else {
			if strings.Contains(content, check.Pattern) {
				issues = append(issues, fmt.Sprintf("found pattern: %s", check.Pattern))
			}
		}
	} else {
		// Default checks.
		if todoPatternRe.MatchString(content) {
			issues = append(issues, "found '// TODO: implement' comment")
		}
		if panicNotImplRe.MatchString(content) {
			issues = append(issues, "found panic(\"not implemented\")")
		}
	}

	passed := len(issues) == 0
	stderr := ""
	if !passed {
		stderr = strings.Join(issues, "; ")
	}

	return Evidence{
		CheckType:   "no-stub",
		Description: check.Description,
		Passed:      passed,
		Stderr:      stderr,
		Duration:    time.Since(start),
	}
}
