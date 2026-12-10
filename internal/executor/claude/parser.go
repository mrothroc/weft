package claude

import (
	"regexp"
	"strconv"
	"strings"

	"wefthq.dev/weft/internal/executor"
)

var (
	percentageRe = regexp.MustCompile(`(\d+)%\s*(?:complete|done|finished)`)
	stepRe       = regexp.MustCompile(`[Ss]tep\s+(\d+)\s+of\s+(\d+)`)
)

// failurePatterns indicate task failure.
var failurePatterns = []string{
	"error:",
	"i was unable to",
	"failed to",
	"compilation failed",
	"build failed",
	"cannot ",
}

// escalationPatterns indicate human intervention needed.
var escalationPatterns = []string{
	"i need clarification",
	"could you clarify",
	"should i ",
	"which approach",
	"i'm unsure",
	"please confirm",
}

// ParseOutput extracts executor protocol events from Claude CLI output.
func ParseOutput(output string) []executor.Event {
	if strings.TrimSpace(output) == "" {
		return []executor.Event{
			executor.FailedEvent{
				Action: executor.ActionFailed,
				Reason: "no output from executor",
			},
		}
	}

	// A classified provider failure takes precedence over the heuristic text
	// patterns below. It is checked FIRST because the heuristics are keyword
	// scans over prose, whereas this reads the CLI's machine-readable markers —
	// and because the remedy for a model rejection (fix a configuration value) is
	// categorically different from the generic "failed to ..." it might otherwise
	// be mistaken for.
	//
	// The captured stream already carries a FULLY RENDERED signal (the transform
	// appends it), so it is reused verbatim rather than re-rendered: rendering
	// again would nest the signal inside its own message.
	if signal, ok := RenderedFailureSignal(output); ok {
		return []executor.Event{executor.FailedEvent{
			Action: executor.ActionFailed,
			Reason: signal,
		}}
	}
	if f, ok := ClassifyStreamFailure(output); ok {
		return []executor.Event{executor.FailedEvent{
			Action: executor.ActionFailed,
			Reason: f.OperatorSignal(),
		}}
	}

	var events []executor.Event
	lower := strings.ToLower(output)

	// Check for progress indicators.
	if m := percentageRe.FindStringSubmatch(lower); m != nil {
		pct, _ := strconv.Atoi(m[1])
		events = append(events, executor.ProgressEvent{
			Action:     executor.ActionProgress,
			Percentage: pct,
			Message:    strings.TrimSpace(m[0]),
		})
	}
	if m := stepRe.FindStringSubmatch(lower); m != nil {
		current, _ := strconv.Atoi(m[1])
		total, _ := strconv.Atoi(m[2])
		pct := 0
		if total > 0 {
			pct = (current * 100) / total
		}
		events = append(events, executor.ProgressEvent{
			Action:     executor.ActionProgress,
			Percentage: pct,
			Message:    strings.TrimSpace(m[0]),
		})
	}

	// Check for escalation.
	for _, pattern := range escalationPatterns {
		if strings.Contains(lower, pattern) {
			// Find the line containing the escalation.
			question := extractLine(output, pattern)
			events = append(events, executor.EscalateEvent{
				Action:   executor.ActionEscalate,
				Question: question,
			})
			return events
		}
	}

	// Check for failure.
	for _, pattern := range failurePatterns {
		if strings.Contains(lower, pattern) {
			reason := extractLine(output, pattern)
			events = append(events, executor.FailedEvent{
				Action: executor.ActionFailed,
				Reason: reason,
			})
			return events
		}
	}

	// Default: treat as completion.
	events = append(events, executor.CompleteEvent{
		Action: executor.ActionComplete,
	})

	return events
}

// extractLine finds the first line containing the pattern (case-insensitive).
func extractLine(output, pattern string) string {
	for _, line := range strings.Split(output, "\n") {
		if strings.Contains(strings.ToLower(line), pattern) {
			return strings.TrimSpace(line)
		}
	}
	return pattern
}
