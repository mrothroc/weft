package verification

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	executor "wefthq.dev/weft/internal/executor"
)

// goCommandRe matches a go test/vet/build command on a TRIMMED line with
// an optional leading bullet. Built from the shared goCommandGrammar
// (parser.go) — see its doc comment for the characterized anchoring
// divergence from goTestRe.
var goCommandRe = regexp.MustCompile(`(?i)(?:^-\s+)?` + goCommandGrammar + `$`)

// ParseSteps extracts verification steps from SDLC acceptance criteria.
// It looks for the **Behavioral:** section and extracts go test/vet/build commands.
//
// Three states are distinguished at the call boundary:
//
//  1. Empty (or whitespace-only) input returns nil steps and a nil error.
//  2. Input yielding N>0 steps returns them with a nil error.
//  3. Non-empty input yielding zero steps returns ErrNoCriteriaParsed
//     (wrapped with the byte count), so a task whose criteria were not
//     understood cannot present as a task with no criteria.
//
// Characterized divergence from ParseAcceptanceCriteria's behavioral
// section (parser.go), preserved on purpose — each caller's behavior is
// pinned by its own tests:
//
//   - Section header: this walker requires the literal "**behavioral:**"
//     (with colon); splitSections accepts any line containing both
//     "behavioral" and "**".
//   - Section end: this walker STOPS at the first other "**"-prefixed
//     header; splitSections only switches on the three known headers and
//     treats unknown "**" lines as section content.
//   - Line matching: this walker trims lines before matching the
//     bullet-optional goCommandRe; parser.go matches the raw line with
//     the bullet-required goTestRe.
func ParseSteps(ac string) ([]executor.VerificationStep, error) {
	if strings.TrimSpace(ac) == "" {
		return nil, nil
	}

	var steps []executor.VerificationStep
	inBehavioral := false

	for _, line := range strings.Split(ac, "\n") {
		trimmed := strings.TrimSpace(line)
		lower := strings.ToLower(trimmed)

		if strings.Contains(lower, "**behavioral:**") {
			inBehavioral = true
			continue
		}
		if strings.HasPrefix(lower, "**") && !strings.Contains(lower, "behavioral") {
			if inBehavioral {
				break // left the behavioral section
			}
			continue
		}

		if !inBehavioral || trimmed == "" {
			continue
		}

		// Try to extract a command.
		if m := goCommandRe.FindStringSubmatch(trimmed); m != nil {
			cmd := strings.TrimSpace(m[1])
			steps = append(steps, executor.VerificationStep{
				Command:          cmd,
				ExpectedExitCode: 0,
				Description:      strings.TrimPrefix(trimmed, "- "),
				Timeout:          (2 * time.Minute).String(),
			})
		} else {
			// Description-only step.
			desc := strings.TrimPrefix(trimmed, "- ")
			if desc != "" {
				steps = append(steps, executor.VerificationStep{
					Description: desc,
				})
			}
		}
	}

	if len(steps) == 0 {
		return nil, fmt.Errorf("%w: %d bytes of acceptance criteria, no steps in a "+
			"recognized sectioned format (**Behavioral:**)", ErrNoCriteriaParsed, len(ac))
	}

	return steps, nil
}
