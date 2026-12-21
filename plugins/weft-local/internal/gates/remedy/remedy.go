// Package remedy builds validated core/result.Remedy values for weft-local gates.
//
// A remedy is display-only advice: core never executes it and never infers
// authority from its result. Every helper here states the command and the
// required authority explicitly so a caller cannot accidentally mark an
// operator-only action as agent-runnable.
package remedy

import (
	"fmt"
	"strings"

	coreresult "wefthq.dev/weft/core/result"
)

// Agent returns an agent-authority remedy for command.
func Agent(command string) *coreresult.Remedy {
	return &coreresult.Remedy{Command: oneLine(command), RequiredAuthority: coreresult.AuthorityAgent}
}

// Operator returns an operator-authority remedy for command.
func Operator(command string) *coreresult.Remedy {
	return &coreresult.Remedy{Command: oneLine(command), RequiredAuthority: coreresult.AuthorityOperator}
}

// Quote single-quotes a shell argument safely.
func Quote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func oneLine(command string) string {
	return strings.Join(strings.Fields(command), " ")
}

// TasksCreate returns the command that adds the first task to an empty plan.
func TasksCreate(projectID, releaseID string) *coreresult.Remedy {
	return Agent(fmt.Sprintf(
		"weft tasks create --project-id %s --release-id %s --name '<title>'",
		valueOr(projectID, "<project-id>"), valueOr(releaseID, "<release-id>"),
	))
}

func valueOr(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

// DefaultForGate returns a generic explicit-run remedy for a gate whose
// producer did not attach a more specific one. The target values stay clearly
// marked as placeholders rather than guessed.
func DefaultForGate(gateName string) *coreresult.Remedy {
	switch gateName {
	case "plan_review", "plan-completeness", "plan-design-coverage", "plan-advisories", "plan-seams":
		return Agent("weft releases review --release-id <release-id>")
	case "code_review":
		return Agent("weft code review --project-id <project-id> --release-id <release-id> --base-ref <base-ref> --root '<absolute-root>' --code-files '<complete-related-files-json>' --guidance '<guidance>'")
	case "design_review":
		return Agent("weft designs review --task-id <task-id>")
	case "acceptance_check":
		return Agent(`weft gate run acceptance_check --evidence '{"root":"<absolute-root>","task_id":"<task-id>"}'`)
	case "verification":
		return Agent(`weft gate run verification --evidence '{"root":"<absolute-root>"}'`)
	case "docs_current":
		return Agent(`weft gate run docs_current --evidence '{"root":"<absolute-root>"}'`)
	case "stochastic_evidence":
		return Agent(`weft gate run stochastic_evidence --evidence '{"evidence":"<evidence>"}'`)
	default:
		return nil
	}
}
