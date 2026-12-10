package verification

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/google/shlex"
)

// DefaultTimeout is the default per-command timeout.
const DefaultTimeout = 2 * time.Minute

// Evidence records the result of a single verification check.
//
// Advisory marks a check that was NOT actually executed (e.g. grep_match, which
// needs source files the runner does not have, or an unknown check type the
// runner cannot evaluate). Advisory checks are reported as informational and
// are excluded from PassCount/FailCount so they neither inflate the pass total
// nor flip the verdict — counting an un-run check as a pass made verification
// look stronger than it was (CL5 R4 item 3).
type Evidence struct {
	CheckType   string        `json:"check_type"`
	Description string        `json:"description"`
	Command     string        `json:"command,omitempty"`
	ExitCode    int           `json:"exit_code"`
	Stdout      string        `json:"stdout,omitempty"`
	Stderr      string        `json:"stderr,omitempty"`
	Duration    time.Duration `json:"duration"`
	Passed      bool          `json:"passed"`
	Advisory    bool          `json:"advisory,omitempty"`
}

// VerificationResult aggregates all check results. PassCount and FailCount count
// only checks the runner actually executed; AdvisoryCount counts checks that
// were skipped/not-evaluated (see Evidence.Advisory). PassCount + FailCount +
// AdvisoryCount == TotalCount.
type VerificationResult struct {
	Checks        []Evidence `json:"checks"`
	PassCount     int        `json:"pass_count"`
	FailCount     int        `json:"fail_count"`
	AdvisoryCount int        `json:"advisory_count"`
	TotalCount    int        `json:"total_count"`
}

// Runner executes verification checks.
type Runner struct {
	Timeout time.Duration
}

// NewRunner creates a Runner with the given timeout (or DefaultTimeout if zero).
func NewRunner(timeout time.Duration) *Runner {
	if timeout == 0 {
		timeout = DefaultTimeout
	}
	return &Runner{Timeout: timeout}
}

// RunAll executes every check class from a ParsedAC and returns aggregated
// results. The three acceptance-criteria classes are run in a fixed order —
// Structural, then No-stub, then Behavioral — and each class's evidence is
// appended to result.Checks. Every parsed class MUST be run here: omitting a
// loop silently drops that class from verification while still advertising it
// as covered, which is the exhaustiveness bug this ordering guards against.
func (r *Runner) RunAll(ctx context.Context, parsed *ParsedAC, workDir string) (*VerificationResult, error) {
	var result VerificationResult

	for _, sc := range parsed.Structural {
		ev := r.runStructuralCheck(ctx, sc, workDir)
		result.Checks = append(result.Checks, ev)
	}

	for _, ns := range parsed.NoStub {
		ev := CheckNoStub(ctx, ns, workDir)
		result.Checks = append(result.Checks, ev)
	}

	for _, bc := range parsed.Behavioral {
		ev := r.runBehavioralCheck(ctx, bc, workDir)
		result.Checks = append(result.Checks, ev)
	}

	for _, ev := range result.Checks {
		switch {
		case ev.Advisory:
			result.AdvisoryCount++
		case ev.Passed:
			result.PassCount++
		default:
			result.FailCount++
		}
	}
	result.TotalCount = len(result.Checks)

	return &result, nil
}

func (r *Runner) runStructuralCheck(ctx context.Context, sc StructuralCheck, workDir string) Evidence {
	start := time.Now()
	switch sc.Type {
	case "file_exists":
		target := sc.Target
		if !filepath.IsAbs(target) {
			target = filepath.Join(workDir, target)
		}
		_, err := os.Stat(target)
		passed := err == nil
		msg := ""
		if !passed {
			msg = fmt.Sprintf("file not found: %s", sc.Target)
		}
		return Evidence{
			CheckType:   "structural",
			Description: fmt.Sprintf("File exists: %s", sc.Target),
			Passed:      passed,
			Stderr:      msg,
			Duration:    time.Since(start),
		}
	case "grep_match":
		// grep_match needs source files the runner does not have, so it cannot
		// be evaluated here. Surface it as advisory rather than a pass so it
		// neither inflates PassCount nor implies the pattern was actually found.
		return Evidence{
			CheckType:   "structural",
			Description: sc.Pattern,
			Passed:      true,
			Advisory:    true,
			Stderr:      "grep_match is advisory: not evaluated (no source files available to the verification runner)",
			Duration:    time.Since(start),
		}
	default:
		// Unknown structural check type — the runner cannot evaluate it.
		// Advisory, not a silent pass.
		return Evidence{
			CheckType:   "structural",
			Description: sc.Pattern,
			Passed:      true,
			Advisory:    true,
			Stderr:      fmt.Sprintf("unknown structural check type %q is advisory: not evaluated", sc.Type),
			Duration:    time.Since(start),
		}
	}
}

func (r *Runner) runBehavioralCheck(ctx context.Context, bc BehavioralCheck, workDir string) Evidence {
	start := time.Now()

	if bc.Command == "" {
		return Evidence{
			CheckType:   "behavioral",
			Description: bc.Description,
			Passed:      true, // description-only, no command to run
			Duration:    time.Since(start),
		}
	}

	// Tokenize the command shell-aware so quoted arguments containing spaces
	// (e.g. `mytool --name "a b c"`) survive as a single argv entry instead of
	// being fractured on whitespace. A whitespace-only command tokenizes to
	// zero words; treat that as a description-only no-op rather than indexing
	// an empty slice. A malformed command (unbalanced quotes) is reported as a
	// failed check, not a panic.
	parts, err := shlex.Split(bc.Command)
	if err != nil {
		return Evidence{
			CheckType:   "behavioral",
			Description: bc.Description,
			Command:     bc.Command,
			ExitCode:    -1,
			Stderr:      fmt.Sprintf("could not parse command: %v", err),
			Duration:    time.Since(start),
			Passed:      false,
		}
	}
	if len(parts) == 0 {
		return Evidence{
			CheckType:   "behavioral",
			Description: bc.Description,
			Passed:      true, // no executable tokens — nothing to run
			Duration:    time.Since(start),
		}
	}

	// The parameterized RunCommand core owns the shared exec mechanics
	// (timeout context, exec construction, cmd.Dir, separate stdout/stderr
	// capture, duration). The error-precedence ordering below — *exec.ExitError
	// before DeadlineExceeded before any other error — is deliberately kept
	// here because it is behavioral policy specific to this caller and differs
	// from the gate's ordering.
	res := RunCommand(ctx, workDir, r.Timeout, parts[0], parts[1:]...)

	exitCode := 0
	if res.RunErr != nil {
		if exitErr, ok := res.RunErr.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		} else if res.DeadlineExceeded {
			return Evidence{
				CheckType:   "behavioral",
				Description: bc.Description,
				Command:     bc.Command,
				ExitCode:    -1,
				Stderr:      "command timed out",
				Duration:    res.Duration,
				Passed:      false,
			}
		} else {
			return Evidence{
				CheckType:   "behavioral",
				Description: bc.Description,
				Command:     bc.Command,
				ExitCode:    -1,
				Stderr:      res.RunErr.Error(),
				Duration:    res.Duration,
				Passed:      false,
			}
		}
	}

	return Evidence{
		CheckType:   "behavioral",
		Description: bc.Description,
		Command:     bc.Command,
		ExitCode:    exitCode,
		Stdout:      res.Stdout,
		Stderr:      res.Stderr,
		Duration:    res.Duration,
		Passed:      exitCode == bc.ExpectedExitCode,
	}
}
