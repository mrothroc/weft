package dispatch

import (
	"context"
	"strings"
	"unicode"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/adhoclease"
)

// RecoveredDispatchAdvice is presentation only. Failure to read a historical
// admission must never invalidate settlement or suggest an incomplete command.
func RecoveredDispatchAdvice(ctx context.Context, source, storeRoot string, result adhoclease.BindingRecoveryResult) string {
	const manual = " After any required repair, rerun manually with the original dispatch selections."
	if result.State != "confirmed" || !result.GuardAbsent || result.RunID == "" || result.Receipt.RunID != result.RunID {
		return ""
	}
	record, err := NewService(Deps{ProjectRoot: storeRoot}).journal().ParkedAdmission(ctx, result.RunID, true)
	if err != nil || record.Run.Placement != "adhoc" {
		return manual
	}
	in, w, contract, err := readFrozenRun(record)
	if err != nil || w == nil || in.Root != source || in.TaskID != result.TaskRef || in.Workflow == "" || in.StageRange != nil {
		return manual
	}
	model := in.Model
	if model == "" && contract.ExecutionSettingsVersion != 0 {
		stage, err := executor.ResolveExecution(executor.TaskLease{RequiredEngine: in.Executor, Contract: contract}, nil)
		if err != nil || checkStageModels(w, in.Executor, contract) != nil {
			return manual
		}
		model = stage.Model
	}
	args := []string{"weft", "tasks", "dispatch", "--task-id", in.TaskID, "--placement", "adhoc", "--executor", in.Executor, "--workflow", in.Workflow}
	if model != "" {
		args = append(args, "--model", model)
	}
	for i, arg := range args {
		if strings.ContainsRune(arg, '`') || strings.IndexFunc(arg, unicode.IsControl) >= 0 || strings.TrimSpace(arg) == "" {
			return manual
		}
		args[i] = shellWord(arg)
	}
	return " Only after checking ownership and completing any required repair, rerun in the original checkout with `" + strings.Join(args, " ") + "`."
}
