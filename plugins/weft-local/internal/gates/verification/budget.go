package verification

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	gate "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/verificationbudget"
)

// Keep an invalid committed budget distinct from optional receipt binding
// failures. A live policy fallback must never hide an unsupported limit.
type budgetError struct{ error }

func (p Policy) validateBudget(path string, ceiling time.Duration) error {
	if len(p.Commands) > 0 {
		maximum := min(verificationbudget.MaxCommands, int((max(ceiling, verificationbudget.Overhead)-verificationbudget.Overhead)/commandTimeout))
		if len(p.Commands) > maximum {
			return &budgetError{commandSchemaError(path, commandsKey, fmt.Sprintf("requested %d commands, maximum %d under gate limit %s. Reduce the command count", len(p.Commands), maximum, ceiling))}
		}
		return nil
	}
	limit := min(maxTimeout, (max(ceiling, verificationbudget.GoFixed)-verificationbudget.GoFixed)/2)
	requested := p.TestTimeout
	if requested == 0 {
		requested = maxTimeout
	}
	if requested > limit {
		need := ""
		if requested <= (math.MaxInt64-verificationbudget.GoFixed)/2 {
			need = fmt.Sprintf(", plan requires %s", verificationbudget.Duration(0, requested))
		}
		return &budgetError{commandSchemaError(path, testTimeoutKey, fmt.Sprintf("requested %s, maximum %s under gate limit %s%s. Reduce test_timeout", requested, limit, ceiling, need))}
	}
	return nil
}

// ValidateProjectBudget is the read-only preflight for a loaded manifest.
// Never run tools or accept a workspace path from a validation request.
func ValidateProjectBudget(root string, declared time.Duration) error {
	policy, err := loadVerificationPolicy(root)
	if err != nil {
		return err
	}
	if err := policy.validateBudget(filepath.Join(root, policy.Source), min(declared, verificationbudget.Maximum)); err != nil {
		return err
	}
	if declared != verificationbudget.Maximum {
		return fmt.Errorf("manifest evaluation_timeout %s differs from evaluator maximum %s. Install matching gate metadata", declared, verificationbudget.Maximum)
	}
	return nil
}

func drained(ctx context.Context) bool {
	drain := executor.AttemptDrainFromContext(ctx)
	return drain == nil || !drain.Unknown()
}

// A failed query can normally trigger a fallback. Never launch another
// command while a previous process may still own the tree.
func runChecked(ctx context.Context, spec execproc.Spec) execproc.Result {
	if !drained(ctx) {
		return execproc.Result{Class: execproc.StartError, Err: errors.New("verification process drain unconfirmed")}
	}
	return execproc.Run(ctx, spec)
}

func commandTimeoutMessage(policy Policy, phase string, limit time.Duration, name string, args []string) string {
	if policy.Environment != nil {
		name = filepath.Base(name)
		args = nil
		if policy.qualifiedPrefix() && phase != "Build" {
			phase += " (verification.go_test)"
		}
	}
	return fmt.Sprintf("%s command timed out after %s — `%.512s`", phase, limit, renderVerificationCommand(name, args))
}
func timeoutEvaluation(message string) Evaluation {
	return Evaluation{Blocked: true, TimeoutSummary: message, Findings: []gate.Finding{{Severity: "INFO", Category: "environment", Message: message, ActionClass: "HUMAN_DECISION", Recommendation: new("")}}}
}

// BlockReason keeps a base timeout visible without reordering candidate findings.
func (e Evaluation) BlockReason() string {
	if e.TimeoutSummary != "" {
		return e.TimeoutSummary
	}
	if e.consumerReason != "" {
		return e.consumerReason
	}
	return e.Findings[0].Message
}

// A phase may spend unused time on setup and cleanup only while all
// remaining commands still fit, including the optional base comparison.
type planWindow struct {
	end   time.Time
	limit time.Duration
	test  time.Duration
}
type planKey struct{}
type phaseTimeout struct{ error }

func reserve(ctx context.Context, phase string, commands, tests int) error {
	p, ok := ctx.Value(planKey{}).(planWindow)
	if !ok {
		return nil
	}
	required := time.Duration(commands)*commandTimeout + time.Duration(tests)*p.test
	if time.Until(p.end) < required {
		return &phaseTimeout{fmt.Errorf("Verification evaluation limit %s leaves insufficient time for %s and remaining checks (%s)", p.limit, phase, required)}
	}
	return nil
}
