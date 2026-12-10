package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

var workspaceResultBranchCmd = &cobra.Command{
	Use:               "result-branch",
	Short:             "Preview or remove one integrated result branch from a completed ad hoc run",
	Args:              cobra.NoArgs,
	PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
	RunE:              unboundInvocation,
}

func init() {
	cmd := workspaceResultBranchCmd
	cmd.Flags().String("root", "", "original source checkout (defaults to the current project)")
	cmd.Flags().String("run-id", "", "run ID reported by completed ad hoc dispatch")
	cmd.Flags().String("integration-target", "", "full local branch or tag that contains the exact lease tip")
	cmd.Flags().Bool("remove", false, "explicitly remove the lease ref using both expected OIDs from preview")
	cmd.Flags().String("expected-tip", "", "full lease tip OID from preview (required with --remove)")
	cmd.Flags().String("expected-target", "", "full raw target OID from preview (required with --remove)")
	workspaceCmd.AddCommand(cmd)
}

func runWorkspaceResultBranch(cmd *cobra.Command, _ []string, inputs runtimepath.ProcessInputs) error {
	runID, _ := cmd.Flags().GetString("run-id")
	req := executor.ResultBranchRequest{}
	req.Target, _ = cmd.Flags().GetString("integration-target")
	req.Remove, _ = cmd.Flags().GetBool("remove")
	req.ExpectedTip, _ = cmd.Flags().GetString("expected-tip")
	req.ExpectedTarget, _ = cmd.Flags().GetString("expected-target")
	report, err := workspaceResultBranch(cmd, inputs, runID, req)
	response := struct {
		RunID string `json:"run_id"`
		executor.ResultBranchReport
		Detail string `json:"detail,omitempty"`
	}{RunID: runID, ResultBranchReport: report}
	if err != nil {
		response.Detail = err.Error()
	}
	writeErr := json.NewEncoder(cmd.OutOrStdout()).Encode(response)
	return errors.Join(err, writeErr)
}

func workspaceResultBranch(cmd *cobra.Command, inputs runtimepath.ProcessInputs, runID string, req executor.ResultBranchRequest) (_ executor.ResultBranchReport, err error) {
	reply := executor.ResultBranchReport{Target: req.Target, Refusal: "invalid_request"}
	if strings.TrimSpace(runID) == "" {
		return reply, errors.New("--run-id is required")
	}
	if err := req.Validate(); err != nil {
		return reply, err
	}
	reply.Refusal = "local_operator_required"
	if err := requireRecoveryOperator(inputs, "result branch removal"); err != nil {
		return reply, err
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
	defer cancel()
	reply.Refusal = "original_runtime_unavailable"
	source, err := workspaceRecoverySource(cmd)
	if err != nil {
		return reply, err
	}
	layout, err := inputs.Paths.ResolveForProject(ctx, source)
	if err != nil {
		return reply, err
	}
	finish, err := maintenance.EnterHost(ctx, source)
	if err != nil {
		return reply, err
	}
	defer func() { err = errors.Join(err, finish()) }()
	authority, err := openWorkspaceRecoveryAttachment(ctx, source, layout, inputs.Paths)
	if err != nil {
		return reply, fmt.Errorf("open the original source and runtime for this run: %w", err)
	}
	defer func() { err = errors.Join(err, authority.Close()) }()
	return dispatch.ResultBranchForRun(ctx, authority, source, layout.Workspaces(), runID, req)
}
