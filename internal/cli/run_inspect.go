package cli

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/adhocstate"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runstate"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

var runInspectCmd = newRunInspectCommand()

func newRunInspectCommand() *cobra.Command {
	inspect := &cobra.Command{Use: "inspect", Short: "Show a run's retained terminal record and engine failure, reconciling late completions", Args: cobra.NoArgs, RunE: unboundInvocation}
	inspect.Flags().String("root", "", "source root containing the run's daemon.db (a non-project root is resolved through adhocstate)")
	inspect.Flags().String("run-id", "", "run ID reported by dispatch")
	return inspect
}

func init() {
	run := &cobra.Command{Use: "run", Short: "Inspect retained execution evidence"}
	run.AddCommand(runInspectCmd, runWaitCmd)
	rootCmd.AddCommand(run)
}

func runInspect(cmd *cobra.Command, _ []string, inputs runtimepath.ProcessInputs) error {
	runID, _ := cmd.Flags().GetString("run-id")
	if strings.TrimSpace(runID) == "" {
		return errors.New("--run-id is required")
	}
	root, _ := cmd.Flags().GetString("root")
	if root == "" {
		root = projectRoot()
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	// A non-project source keeps its ad hoc state under the runtime root, keyed
	// by the canonical source path. Resolve through the same owner the dispatch
	// used; never assume <root>/.weft. The runtime inputs arrive from the
	// invocation's composition root, never captured inline here.
	resolved, err := adhocstate.Resolve(cmd.Context(), inputs.Paths, root)
	if err != nil {
		return err
	}
	if canReconcileRun(inputs, resolved) {
		if err = dispatch.ReconcileLateComplete(cmd.Context(), inputs.Paths, resolved.SourceRoot, resolved.StoreRoot, runID, app.OpenAdhocRecoverySession); err != nil {
			return err
		}
	}
	dbPath := filepath.Join(resolved.StoreRoot, storepaths.DirName, storepaths.DaemonDBFileName)
	inspection, err := adhoclease.InspectTerminal(cmd.Context(), dbPath, runID)
	if err != nil {
		return err
	}
	confirmed := inspection.Kind != ""
	if !confirmed {
		prepared, err := runstate.New(dbPath).InspectTerminal(cmd.Context(), runID)
		if err != nil {
			return err
		}
		if inspection.Snapshot == nil {
			inspection = prepared
		} else if prepared.Attempt == inspection.Attempt {
			inspection.Kind, inspection.Reason, inspection.Diagnostic = prepared.Kind, prepared.Reason, prepared.Diagnostic
		}
	}
	if inspection.Attempt == 0 {
		return errors.New("no terminal record retained for this run")
	}
	// Host-recorded gate audits only: a task-backed run keeps its gate records in
	// the plugin's SDLC store, which this host command cannot read.
	gateEvaluations, err := adhoclease.InspectGateEvaluations(cmd.Context(), dbPath, runID)
	if err != nil {
		return err
	}
	codeReviewStatus := dispatch.CodeReviewStatus(gateEvaluations)
	if len(gateEvaluations) == 0 {
		codeReviewStatus = publishedCodeReviewStatus(cmd, inputs.Paths, resolved, runID)
	}
	var terminal *runInspectionTerminal
	if inspection.Kind != "" {
		terminal = &runInspectionTerminal{Kind: inspection.Kind, Reason: inspection.Reason}
	}
	environmentProblem, err := inspectRunEnvironmentProblem(cmd.Context(), root, dbPath, runID, inspection.Reason)
	if err != nil {
		return err
	}
	var result any
	if inspection.Snapshot != nil && inspection.Snapshot.Ref != nil {
		result = executor.SnapshotResultReference(*inspection.Snapshot.Ref)
	}
	return json.NewEncoder(cmd.OutOrStdout()).Encode(runInspection{
		RunID:              runID,
		Attempt:            inspection.Attempt,
		TerminalConfirmed:  confirmed,
		Diagnostic:         inspection.Diagnostic,
		Terminal:           terminal,
		EnvironmentProblem: environmentProblem,
		ResultReference:    result,
		GateEvaluations:    projectGateEvaluations(gateEvaluations),
		CodeReviewStatus:   codeReviewStatus,
	})
}

// publishedCodeReviewStatus reads the status the dispatch stored with its
// terminal outcome, the only host copy for a task-backed run. The rest of the
// inspection stands without it, so an unreadable record is reported on stderr.
func publishedCodeReviewStatus(cmd *cobra.Command, inputs runtimepath.Inputs, resolved adhocstate.Resolved, runID string) string {
	layout, err := inputs.Layout()
	if err == nil {
		var view *dispatch.RunTerminal
		view, err = dispatch.ReadRunOutcome(layout, resolved.StoreRoot, resolved.SourceRoot, runID, outcomeProducerBusy)
		if view != nil {
			return view.CodeReviewStatus
		}
	}
	if err != nil && !errors.Is(err, dispatch.ErrRunUnknown) {
		cmd.PrintErrf("code review status unavailable: %v\n", err)
	}
	return ""
}

// runInspection is the run inspect JSON object. Terminal carries the retained
// terminal record even when its reason has no engine-exit diagnostic, such as
// an adapter-classified authentication failure. GateEvaluations reports only
// host-recorded (ad hoc) evaluations; task-backed records live in the plugin
// store.
type runInspection struct {
	RunID              string                           `json:"run_id"`
	Attempt            uint64                           `json:"attempt"`
	TerminalConfirmed  bool                             `json:"terminal_confirmed"`
	Diagnostic         *executor.FailureDiagnostic      `json:"diagnostic"`
	Terminal           *runInspectionTerminal           `json:"terminal,omitempty"`
	EnvironmentProblem *runInspectionEnvironmentProblem `json:"environment_problem,omitempty"`
	ResultReference    any                              `json:"result_reference,omitempty"`
	GateEvaluations    []gateEvaluationJSON             `json:"gate_evaluations,omitempty"`
	CodeReviewStatus   string                           `json:"code_review_status,omitempty"`
}

type runInspectionTerminal struct {
	Kind   string `json:"kind"`
	Reason string `json:"reason,omitempty"`
}

// Keep passive inspection available outside the original operator scope.
func canReconcileRun(inputs runtimepath.ProcessInputs, state adhocstate.Resolved) bool {
	journal := filepath.Join(state.StoreRoot, storepaths.DirName, storepaths.DaemonDBFileName)
	return !explicitDBSelection() && requireRecoveryOperator(inputs, "run reconciliation") == nil && validateIssuerJournalScope(journal) == nil
}
