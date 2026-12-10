package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

func init() { workspaceCmd.AddCommand(newWorkspaceDiscardHeldCommand()) }

// newWorkspaceDiscardHeldCommand is the audited operator discard of one held
// built-in tmpdir recovery queue row, fenced on what recovery-list reported.
func newWorkspaceDiscardHeldCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "recovery-discard-held LEASE_FINGERPRINT --expected-generation N --reason TEXT [--root DIR] [--request-id UUID] [--json]",
		Short: "Audit and discard one held tmpdir recovery row; the allocation is kept",
		Long: `Discard one held built-in tmpdir recovery row listed by weft workspace recovery-list.

The provider marks the queue row failed and frees the task for redispatch. It
never deletes the allocation directory: export what you need, then prune it by
hand. Release any process-capacity hold on the row first with weft worker release-hold.`,
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 1 {
				return holdCLIError(2, "invalid_arguments", "recovery-discard-held requires one lease fingerprint")
			}
			return nil
		},
	}
	cmd.Flags().String("root", "", "source checkout (defaults to the current project)")
	cmd.Flags().String("expected-generation", "", "lease_generation shown by recovery-list (required)")
	cmd.Flags().String("reason", "", "reason for discarding the held row (required)")
	cmd.Flags().String("request-id", "", "stable operation UUID for exact retry")
	cmd.Flags().Bool("json", false, "emit the immutable discard receipt as JSON")
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, _ error) error {
		return holdCLIError(2, "invalid_arguments", "invalid recovery-discard-held flags")
	})
	cmd.RunE = runWorkspaceDiscardHeld
	return cmd
}

// errDiscardHeldOperator keeps release-hold's operator exit status and the
// recovery family's refusal wording.
var errDiscardHeldOperator = holdCLIError(5, "tmpdir_recovery_operator_required", "tmpdir recovery discard requires local operator process credentials")

func runWorkspaceDiscardHeld(cmd *cobra.Command, args []string) error {
	jsonMode, _ := cmd.Flags().GetBool("json")
	operation, _ := cmd.Flags().GetString("request-id")
	finish := func(e *processHoldCLIError) error { return finishOperatorCLIError(cmd, jsonMode, operation, e) }
	generation, _ := cmd.Flags().GetString("expected-generation")
	reason, _ := cmd.Flags().GetString("reason")
	if operation == "" {
		operation = uuid.NewString()
	}
	p := public.WorkspaceRecoveryDiscardHeldParams{LeaseFingerprint: args[0], ExpectedLeaseGeneration: generation, OperationID: operation, Reason: reason}
	raw, err := json.Marshal(p)
	if err != nil {
		return finish(holdCLIError(2, "invalid_arguments", "invalid tmpdir recovery discard intent"))
	}
	if _, err = public.DecodeWorkspaceRecoveryDiscardHeldParams(raw); err != nil {
		return finish(holdCLIError(2, "invalid_arguments", "invalid tmpdir recovery discard intent"))
	}
	if os.Getenv("WEFT_WORKER_CREDENTIAL") != "" {
		return finish(errDiscardHeldOperator)
	}
	source, err := workspaceRecoverySource(cmd)
	if err != nil {
		return finish(holdCLIError(2, "invalid_arguments", "invalid --root source checkout"))
	}
	router, cleanup, err := newOneShotDaemonRouter(source, "workspace recovery-discard-held", public.MethodWorkspaceRecoveryDiscardHeld)
	if err != nil {
		if refused := selectedStoreRefusal(err); refused != nil {
			return finish(holdCLIError(1, "tmpdir_recovery_discard_failed", refused.Error()))
		}
		return finish(holdCLIError(1, "tmpdir_recovery_discard_failed", "cannot resolve the storage provider"))
	}
	defer cleanup()
	if err = router.ValidateBindings("workspace recovery-discard-held"); err != nil {
		return finish(holdCLIError(1, "tmpdir_recovery_discard_failed", "storage provider binding changed"))
	}
	if _, err = fmt.Fprintf(cmd.ErrOrStderr(), "discard operation_id=%s\n", operation); err != nil {
		return finish(holdCLIError(1, "tmpdir_recovery_discard_failed", "cannot record tmpdir recovery discard operation id"))
	}
	unknown := holdCLIError(6, "tmpdir_recovery_discard_outcome_unknown", "tmpdir recovery discard outcome unknown; retry the same request id and intent")
	var result public.WorkspaceRecoveryDiscardHeldResult
	err = routeDaemonMethod(cmd.Context(), router, "worker-operator", public.MethodWorkspaceRecoveryDiscardHeld, p, &result, func(err error) error { return err })
	if err != nil {
		var protocol *plugin.ProtocolError
		if errors.As(err, &protocol) {
			switch protocol.ErrorKind() {
			case public.ErrorKindTmpdirRecoveryConflict:
				return finish(holdCLIError(4, "tmpdir_recovery_conflict", "held row, generation or operation changed; rerun weft workspace recovery-list"))
			case public.ErrorKindTmpdirRecoveryProcessHeld:
				return finish(holdCLIError(4, "tmpdir_recovery_process_held", "release the row's process-capacity hold first with weft worker release-hold"))
			case public.ErrorKindTmpdirRecoveryOperatorRequired:
				return finish(errDiscardHeldOperator)
			case public.ErrorKindMethodNotFound, "strict_json_upgrade_required":
				return finish(holdCLIError(3, "tmpdir_recovery_discard_unsupported", "the storage provider does not support audited tmpdir recovery discard"))
			case "tmpdir_recovery_discard_failed":
				return finish(holdCLIError(1, "tmpdir_recovery_discard_failed", "tmpdir recovery discard rolled back"))
			}
		}
		return finish(unknown)
	}
	a := result.Audit
	if a.OperationID != p.OperationID || a.LeaseFingerprint != p.LeaseFingerprint || a.LeaseGeneration != p.ExpectedLeaseGeneration || a.Reason != p.Reason {
		return finish(holdCLIError(6, "tmpdir_recovery_discard_outcome_unknown", "discard receipt does not match this operation; retry the same request id and intent"))
	}
	if jsonMode {
		if err := json.NewEncoder(cmd.OutOrStdout()).Encode(result); err != nil {
			return unknown
		}
		return nil
	}
	if _, err = fmt.Fprintf(cmd.OutOrStdout(), "discarded held tmpdir row lease_fingerprint=%s generation=%s task=%s task_effect=%s allocation=%s audit_id=%s operation_id=%s replayed=%t\n",
		a.LeaseFingerprint, a.LeaseGeneration, a.TaskID, a.TaskEffect, a.RuntimeLocator, a.AuditID, a.OperationID, result.Replayed); err != nil {
		return unknown
	}
	if err := json.NewEncoder(cmd.OutOrStdout()).Encode(a); err != nil {
		return unknown
	}
	return nil
}
