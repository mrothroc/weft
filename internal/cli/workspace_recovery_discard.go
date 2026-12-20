package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func newWorkspaceDiscardCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:               "recovery-discard <workspace-id> --expected-record <digest> --reason <text>",
		Short:             "Audit and discard one eligible retained ad hoc workspace",
		Args:              cobra.ExactArgs(1),
		PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
		RunE:              unboundInvocation,
	}
	cmd.Flags().String("root", "", "original source checkout (defaults to the current project)")
	cmd.Flags().String("expected-record", "", "record digest from recovery-list (required)")
	cmd.Flags().String("reason", "", "reason for discarding retained inspection files (required)")
	return cmd
}

func runWorkspaceRecoveryDiscard(cmd *cobra.Command, args []string, inputs runtimepath.ProcessInputs) (err error) {
	digest, _ := cmd.Flags().GetString("expected-record")
	reason, _ := cmd.Flags().GetString("reason")
	req := adhoclease.WorkspaceDiscardRequest{WorkspaceID: args[0], Digest: digest, Reason: reason}
	if err := req.Validate(); err != nil {
		return err
	}
	if err := requireRecoveryOperator(inputs, "discard"); err != nil {
		return err
	}
	source, layout, err := workspaceRecoveryScopeWithInputs(cmd, inputs.Paths)
	if err != nil {
		return err
	}
	req.Source = source
	ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
	defer cancel()
	finish, err := maintenance.EnterHost(ctx, source)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, finish()) }()
	authority, err := openWorkspaceRecoveryAttachment(ctx, source, layout, inputs.Paths)
	if err != nil {
		return err
	}
	defer func() { _ = authority.Close() }()
	operationID := authority.WorkspaceDiscardOperationID(req.WorkspaceID)
	if _, err := fmt.Fprintf(cmd.ErrOrStderr(), "discard operation_id=%s\n", operationID); err != nil {
		return err
	}
	result, err := authority.DiscardInspectionWorkspace(ctx, req)
	var incomplete *adhoclease.WorkspaceDiscardIncomplete
	if errors.As(err, &incomplete) {
		return workspaceDiscardNext(incomplete, req, inputs.Paths.RuntimeDir)
	}
	var refusal *adhoclease.WorkspaceDiscardRefusal
	if errors.As(err, &refusal) {
		return workspaceDiscardRefusalMessage(refusal, inputs.Paths.RuntimeDir)
	}
	if err != nil {
		return fmt.Errorf("workspace discard refused: %w", err)
	}
	if err := json.NewEncoder(cmd.OutOrStdout()).Encode(result); err != nil {
		incomplete := &adhoclease.WorkspaceDiscardIncomplete{OperationID: operationID, State: "confirmed"}
		return workspaceDiscardNext(incomplete, req, inputs.Paths.RuntimeDir)
	}
	return nil
}

func workspaceDiscardNext(incomplete *adhoclease.WorkspaceDiscardIncomplete, req adhoclease.WorkspaceDiscardRequest, runtimeDir string) error {
	quote := func(value string) string {
		return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
	}
	command := "weft workspace recovery-list --root " + quote(req.Source)
	if incomplete.State != "uncertain" {
		command = "weft workspace recovery-discard " + req.WorkspaceID + " --root " + quote(req.Source) +
			" --expected-record " + req.Digest + " --reason " + quote(req.Reason)
	}
	if runtimeDir != "" {
		command = "WEFT_RUNTIME_DIR=" + quote(runtimeDir) + " " + command
	}
	var evidence *adhoclease.WorkspaceEvidenceIncomplete
	switch {
	case errors.As(incomplete, &evidence):
		return fmt.Errorf("%s. %w. Run %s", incomplete, evidence, command)
	case incomplete.Err != nil:
		return fmt.Errorf("%s: %w. Run %s", incomplete, incomplete.Err, command)
	default:
		return fmt.Errorf("%s. Run %s", incomplete, command)
	}
}

// workspaceDiscardRefusalMessage renders a typed refusal for recovery-discard.
func workspaceDiscardRefusalMessage(refusal *adhoclease.WorkspaceDiscardRefusal, runtimeDir string) error {
	return workspaceRefusalMessage("discard", refusal, runtimeDir)
}

// workspaceRefusalMessage renders a typed refusal and its supported next command
// for any workspace-recovery verb, while remaining unwrappable to the typed
// refusal. Dynamic flag values are shell-quoted the same way workspaceDiscardNext
// quotes them; a missing next command says so plainly.
func workspaceRefusalMessage(verb string, refusal *adhoclease.WorkspaceDiscardRefusal, runtimeDir string) error {
	message := "workspace " + verb + " refused: " + refusal.Code + ": " + refusal.Reason
	if len(refusal.Next) == 0 {
		message += ". No supported command removes this workspace yet"
		return &workspaceDiscardRefusalError{refusal: refusal, message: message}
	}
	command := workspaceDiscardNextCommand(refusal.Next)
	if runtimeDir != "" {
		command = "WEFT_RUNTIME_DIR=" + shellQuoteWorkspaceArg(runtimeDir) + " " + command
	}
	message += ". Run " + command
	return &workspaceDiscardRefusalError{refusal: refusal, message: message}
}

// workspaceDiscardRefusalError keeps the rendered message while remaining
// errors.As-able to the typed *WorkspaceDiscardRefusal (and, through it,
// ErrConflict).
type workspaceDiscardRefusalError struct {
	refusal *adhoclease.WorkspaceDiscardRefusal
	message string
}

func (e *workspaceDiscardRefusalError) Error() string { return e.message }
func (e *workspaceDiscardRefusalError) Unwrap() error { return e.refusal }

// workspaceDiscardNextCommand joins a next-command argv, single-quoting the
// values that may carry arbitrary text (after --root and --reason).
func workspaceDiscardNextCommand(argv []string) string {
	parts := make([]string, len(argv))
	for i, arg := range argv {
		parts[i] = arg
		if i > 0 && (argv[i-1] == "--root" || argv[i-1] == "--reason") {
			parts[i] = shellQuoteWorkspaceArg(arg)
		}
	}
	return strings.Join(parts, " ")
}

func shellQuoteWorkspaceArg(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}
