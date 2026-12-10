package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/poolstore"
	"wefthq.dev/weft/internal/plugin"
)

type processHoldCLIError struct {
	status        int
	code, message string
}

func (e *processHoldCLIError) Error() string { return e.message }
func (e *processHoldCLIError) ExitCode() int { return e.status }
func holdCLIError(status int, code, message string) *processHoldCLIError {
	return &processHoldCLIError{status, code, message}
}

func processHoldOperatorRequired() *processHoldCLIError {
	return holdCLIError(5, "process_hold_operator_required", "authenticated operator required for process-hold release")
}

func announceProcessHoldRelease(cmd *cobra.Command, operation string) *processHoldCLIError {
	if _, err := fmt.Fprintf(cmd.ErrOrStderr(), "release operation_id=%s\n", operation); err != nil {
		return holdCLIError(1, "process_hold_release_failed", "cannot record process-hold operation id")
	}
	return nil
}

// finishOperatorCLIError writes an audited operator command's stable JSON
// error body when requested and returns the coded error unchanged.
func finishOperatorCLIError(cmd *cobra.Command, jsonMode bool, operation string, e *processHoldCLIError) error {
	if jsonMode {
		body := struct {
			Error struct {
				Code        string `json:"code"`
				Message     string `json:"message"`
				OperationID string `json:"operation_id,omitempty"`
			} `json:"error"`
		}{}
		body.Error.Code = e.code
		body.Error.Message = e.message
		if id, err := uuid.Parse(operation); err == nil && id.String() == operation {
			body.Error.OperationID = operation
		}
		if err := json.NewEncoder(cmd.OutOrStdout()).Encode(body); err != nil {
			// Preserve the operation outcome even when its diagnostic cannot
			// be written; output failure cannot establish rollback.
			return e
		}
		cmd.SilenceErrors = true
		cmd.SilenceUsage = true
	}
	return e
}

func newWorkerReleaseHoldCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "release-hold HOLD_ID --expected-revision REV --reason TEXT [--request-id UUID] [--json]", Short: "Explicitly release one unproven process-capacity hold", Args: func(_ *cobra.Command, args []string) error {
		if len(args) != 1 {
			return holdCLIError(2, "invalid_arguments", "release-hold requires one hold identifier")
		}
		return nil
	}}
	cmd.Flags().String("expected-revision", "", "hold revision observed in worker list (required)")
	cmd.Flags().String("reason", "", "reason for accepting unproven process drain (required)")
	cmd.Flags().String("request-id", "", "stable operation UUID for exact retry")
	cmd.Flags().Bool("json", false, "emit the immutable release receipt as JSON")
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, _ error) error {
		return holdCLIError(2, "invalid_arguments", "invalid release-hold flags")
	})
	cmd.RunE = runWorkerReleaseHold
	return cmd
}

func runWorkerReleaseHold(cmd *cobra.Command, args []string) error {
	jsonMode, _ := cmd.Flags().GetBool("json")
	operation, _ := cmd.Flags().GetString("request-id")
	finish := func(e *processHoldCLIError) error { return finishOperatorCLIError(cmd, jsonMode, operation, e) }
	revisionRaw, _ := cmd.Flags().GetString("expected-revision")
	revision, err := strconv.ParseUint(revisionRaw, 10, 64)
	reason, _ := cmd.Flags().GetString("reason")
	if operation == "" {
		operation = uuid.NewString()
	}
	p := public.WorkerReleaseHoldParams{ExpectedHoldRevision: revision, OperationID: operation, Reason: reason}
	if len(args) == 1 {
		p.HoldID = args[0]
	}
	raw, _ := json.Marshal(p)
	if err != nil || strconv.FormatUint(revision, 10) != revisionRaw {
		return finish(holdCLIError(2, "invalid_arguments", "invalid process-hold release intent"))
	}
	if _, err = public.DecodeWorkerReleaseHoldParams(raw); err != nil {
		return finish(holdCLIError(2, "invalid_arguments", "invalid process-hold release intent"))
	}
	if os.Getenv("WEFT_WORKER_CREDENTIAL") != "" {
		return finish(processHoldOperatorRequired())
	}
	root := projectRoot()
	result, found, err := tryReleaseCoreProcessHold(cmd, root, p)
	if err != nil {
		var coded *processHoldCLIError
		switch {
		case errors.As(err, &coded):
			return finish(coded)
		case errors.Is(err, poolstore.ErrConflict):
			return finish(holdCLIError(4, "process_hold_conflict", "process hold or operation revision changed"))
		case errors.Is(err, poolstore.ErrInvalid):
			return finish(holdCLIError(2, "invalid_arguments", "invalid process-hold release intent"))
		default:
			return finish(holdCLIError(6, "process_hold_release_outcome_unknown", "process-hold release outcome unknown; retry the same request id and intent"))
		}
	}
	if found {
		return finishProcessHoldRelease(cmd, jsonMode, "pool", p, result)
	}
	router, cleanup, err := newOneShotDaemonRouter(root, "worker release-hold", public.MethodWorkerReleaseHold)
	if err != nil {
		if refused := selectedStoreRefusal(err); refused != nil {
			return finish(holdCLIError(1, "process_hold_release_failed", refused.Error()))
		}
		return finish(holdCLIError(1, "process_hold_release_failed", "cannot resolve process-hold provider"))
	}
	defer cleanup()
	policy := capturedProcessDrainPolicy(router)
	if !policy.HoldsUnknown {
		return finish(holdCLIError(3, "process_hold_release_unsupported", fmt.Sprintf("provider %s does not support audited process-hold release", policy.Provider)))
	}
	if err = router.ValidateBindings("worker release-hold"); err != nil {
		return finish(holdCLIError(1, "process_hold_release_failed", "process-hold provider binding changed"))
	}
	if err := announceProcessHoldRelease(cmd, operation); err != nil {
		return finish(err)
	}
	err = routeDaemonMethod(cmd.Context(), router, "worker-operator", public.MethodWorkerReleaseHold, p, &result, func(err error) error { return err })
	if err != nil {
		var protocol *plugin.ProtocolError
		if errors.As(err, &protocol) {
			switch protocol.ErrorKind() {
			case public.ErrorKindProcessHoldConflict:
				return finish(holdCLIError(4, "process_hold_conflict", "process hold or operation revision changed"))
			case public.ErrorKindProcessHoldOperatorRequired:
				return finish(processHoldOperatorRequired())
			case public.ErrorKindMethodNotFound, "strict_json_upgrade_required":
				return finish(holdCLIError(3, "process_hold_release_unsupported", fmt.Sprintf("provider %s does not support audited process-hold release", policy.Provider)))
			case "process_hold_release_failed":
				return finish(holdCLIError(1, "process_hold_release_failed", "process-hold release rolled back"))
			}
		}
		return finish(holdCLIError(6, "process_hold_release_outcome_unknown", "process-hold release outcome unknown; retry the same request id and intent"))
	}
	return finishProcessHoldRelease(cmd, jsonMode, policy.Provider, p, result)
}

func finishProcessHoldRelease(cmd *cobra.Command, jsonMode bool, provider string, p public.WorkerReleaseHoldParams, result public.WorkerReleaseHoldResult) error {
	a := result.Audit
	if a.Provider != provider || a.OperationID != p.OperationID || a.HoldID != p.HoldID || a.ExpectedHoldRevision != p.ExpectedHoldRevision || a.ResultingHoldRevision != p.ExpectedHoldRevision+1 || a.Reason != p.Reason {
		return finishOperatorCLIError(cmd, jsonMode, p.OperationID, holdCLIError(6, "process_hold_release_outcome_unknown", "process-hold receipt does not match this operation; retry the same request id and intent"))
	}
	if jsonMode {
		if err := json.NewEncoder(cmd.OutOrStdout()).Encode(result); err != nil {
			return holdCLIError(6, "process_hold_release_outcome_unknown", "cannot write committed process-hold receipt; retry the same request id and intent")
		}
		return nil
	}
	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "released hold=%s revision=%d->%d queue_effect=%s audit_id=%s operation_id=%s replayed=%t\n", a.HoldID, a.ExpectedHoldRevision, a.ResultingHoldRevision, a.QueueEffect, a.AuditID, a.OperationID, result.Replayed); err != nil {
		return holdCLIError(6, "process_hold_release_outcome_unknown", "cannot write committed process-hold receipt; retry the same request id and intent")
	}
	if err := json.NewEncoder(cmd.OutOrStdout()).Encode(a); err != nil {
		return holdCLIError(6, "process_hold_release_outcome_unknown", "cannot write committed process-hold receipt; retry the same request id and intent")
	}
	return nil
}
