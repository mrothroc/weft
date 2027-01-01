package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sort"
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
	inspect.Flags().String("output-format", "json", "output format: json or text")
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
	stepTimings, err := adhoclease.InspectStepTimings(cmd.Context(), dbPath, runID)
	if err != nil {
		return err
	}
	projectedGates := projectGateEvaluations(gateEvaluations)
	applyGateStepTimings(projectedGates, stepTimings)
	steps := projectRunSteps(stepTimings)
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
	report := runInspection{
		RunID:              runID,
		Attempt:            inspection.Attempt,
		TerminalConfirmed:  confirmed,
		Diagnostic:         inspection.Diagnostic,
		Terminal:           terminal,
		EnvironmentProblem: environmentProblem,
		ResultReference:    result,
		GateEvaluations:    projectedGates,
		Steps:              steps,
		CodeReviewStatus:   codeReviewStatus,
	}
	format, _ := cmd.Flags().GetString("output-format")
	if format == "" {
		format = "json"
	}
	switch format {
	case "json":
		return json.NewEncoder(cmd.OutOrStdout()).Encode(report)
	case "text":
		return writeRunInspectionText(cmd.OutOrStdout(), report)
	default:
		return fmt.Errorf("unsupported output format %q (want json or text)", format)
	}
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
	Steps              []runInspectionStep              `json:"steps,omitempty"`
	CodeReviewStatus   string                           `json:"code_review_status,omitempty"`
}

type runInspectionStep struct {
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Stage      string `json:"stage,omitempty"`
	GateName   string `json:"gate_name,omitempty"`
	FromState  string `json:"from_state,omitempty"`
	ToState    string `json:"to_state,omitempty"`
	Attempt    int    `json:"attempt,omitempty"`
	StartedAt  string `json:"started_at"`
	FinishedAt string `json:"finished_at"`
}

type runInspectionTerminal struct {
	Kind   string `json:"kind"`
	Reason string `json:"reason,omitempty"`
}

func projectRunSteps(records []executor.StepTimingRecord) []runInspectionStep {
	if len(records) == 0 {
		return nil
	}
	steps := make([]runInspectionStep, 0, len(records))
	for _, record := range records {
		steps = append(steps, runInspectionStep{
			Name: record.Name, Kind: record.Kind, Stage: record.Stage,
			GateName: record.GateName, FromState: record.FromState, ToState: record.ToState, Attempt: record.Attempt,
			StartedAt: record.StartedAt, FinishedAt: record.FinishedAt,
		})
	}
	sort.SliceStable(steps, func(i, j int) bool {
		if steps[i].StartedAt != steps[j].StartedAt {
			return steps[i].StartedAt < steps[j].StartedAt
		}
		return steps[i].FinishedAt < steps[j].FinishedAt
	})
	return steps
}

func applyGateStepTimings(gates []gateEvaluationJSON, records []executor.StepTimingRecord) {
	type key struct {
		name, from, to string
		attempt        int
	}
	queues := map[key][]executor.StepTimingRecord{}
	for _, record := range records {
		if record.Kind != "gate" || record.GateName == "" {
			continue
		}
		k := key{record.GateName, record.FromState, record.ToState, record.Attempt}
		queues[k] = append(queues[k], record)
	}
	for i := range gates {
		k := key{gates[i].GateName, gates[i].FromState, gates[i].ToState, gates[i].Attempt}
		pending := queues[k]
		if len(pending) == 0 {
			continue
		}
		gates[i].StartedAt = pending[0].StartedAt
		gates[i].FinishedAt = pending[0].FinishedAt
		queues[k] = pending[1:]
	}
}

func writeRunInspectionText(w io.Writer, report runInspection) error {
	if _, err := fmt.Fprintf(w, "run_id=%s attempt=%d terminal_confirmed=%t\n", report.RunID, report.Attempt, report.TerminalConfirmed); err != nil {
		return err
	}
	if report.Terminal != nil {
		if _, err := fmt.Fprintf(w, "terminal_kind=%s terminal_reason=%q\n", report.Terminal.Kind, report.Terminal.Reason); err != nil {
			return err
		}
	}
	for _, step := range report.Steps {
		if _, err := fmt.Fprintf(w, "step=%s kind=%s started_at=%s finished_at=%s\n", step.Name, step.Kind, step.StartedAt, step.FinishedAt); err != nil {
			return err
		}
	}
	return nil
}

// Keep passive inspection available outside the original operator scope.
func canReconcileRun(inputs runtimepath.ProcessInputs, state adhocstate.Resolved) bool {
	journal := filepath.Join(state.StoreRoot, storepaths.DirName, storepaths.DaemonDBFileName)
	return !explicitDBSelection() && requireRecoveryOperator(inputs, "run reconciliation") == nil && validateIssuerJournalScope(journal) == nil
}
