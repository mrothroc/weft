package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/cli/pluginproxy"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/placement"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// dispatchInvoker is the surface-neutral seam `weft tasks dispatch` drives.
// *mcp.DaemonTool satisfies it via DispatchTask, which reuses the exact MCP
// enqueue implementation. Declared as an interface so tests can inject a real
// (or fake) tool without booting the full App.
type dispatchInvoker interface {
	DispatchTask(ctx context.Context, p mcp.DispatchParams) (string, error)
}

// tasksDispatchInvokerFactory resolves the dispatch invoker. It is a package var
// so tests can substitute a wired DaemonTool and assert the enqueue->lease
// round-trip without a full App boot (mirrors the taskWatch*Factory seams).
var tasksDispatchInvokerFactory = defaultDispatchInvoker

func defaultDispatchInvoker() (dispatchInvoker, error) {
	if cliApp == nil {
		return nil, errDispatchAppUninitialized
	}
	tool := cliApp.DaemonTool()
	if tool == nil {
		return nil, fmt.Errorf("task dispatch unavailable: no daemon tool configured")
	}
	return tool, nil
}

const tasksDispatchParent = "tasks"

var tasksDispatchCmd = newTasksDispatchCommand()

func init() {
	pluginproxy.RegisterStaticSubcommand(tasksDispatchParent, tasksDispatchCmd)
}

func newTasksDispatchCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "dispatch [task-id]",
		Short: "Dispatch a task to a pool, the foreground, or a registered placement",
		Long: `Dispatch a task to placement=pool, or execute once in the foreground with
--placement adhoc --executor <engine> [--model <model>]. Pool is the default.
Use --placement NAME to dispatch a stored task to a registered placement.
Use --image-selection to pass an optional image reference to that provider.
Adhoc runs the selected workflow in a provisioned checkout, without worker
registration, a running daemon, remote control plane or worker credentials.
Use --prompt instead of a task-id; adhoc prompts need no --project-id and create
no task. Pool prompts require --project-id. --root selects source context for
adhoc. Stored tasks require a resolved workflow. --force applies to stored-task
prerequisite policy after workflow resolution. For a taskless ad hoc prompt it
skips automatic selection. Flat prompt execution reports the actual gate roster.
The retained local result branch, repository, base and head are printed; no push
or integration is performed. Interrupted recovery material may be retained.
The ad hoc result's engine_provenance is the run default: the dispatch executor
and --model (or the executor's configured default when --model is omitted).
Each executed stage also reports its effective stage, engine, model and source
(stage, .weft/execution.local.yaml, --model or executor-default) as
stage_provenance entries in JSON and one stage_provenance line in text.

For a completed task, use --placement adhoc --fix-base weft/lease/<id>
--fix-feedback-file <path> to start a fresh engine at the unmerged local
result. Both flags are required together. The provider must support audited
reopening. This preserves the approved design and never resumes a session.

Use --stage-range ENTRY..END for an ad hoc task workflow range. End-state
work is excluded; successful bounded execution reports outcome=range_completed.

The primary script contract is outcome=<typed-name>; exit codes are secondary:
 completed=0; range_completed=0; gate_refused=1; refused/infrastructure_error=2; escalated=3;
 4=unassigned; failed/environment_problem/execution_timeout/run_timeout/engine_rate_limited/engine_unauthenticated=5; lease_lost=6; recovery_required=7;
 delivery_unconfirmed=8; automatic enqueue failure=9 (run_exit_code retains the run status); interrupted=130.
Pool returns queue acceptance; adhoc waits for the run's terminal observation.
For a stored ad hoc task, supply --design-cleared-by and --design-cleared-reason
together to authorise one claim by a replacement executor. Check authorship.outcome
and authorship.reason separately from the run outcome. Older providers report
authorship_status=unavailable and cannot accept a handoff.`,
		Args:          cobra.MaximumNArgs(1),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE:          func(cmd *cobra.Command, args []string) error { return runTasksDispatchCommand(cmd, args) },
	}
	addDispatchString(cmd.Flags(), "fix-base", "unmerged local retained result ref for this task (requires --fix-feedback-file)")
	addDispatchString(cmd.Flags(), "fix-feedback-file", "UTF-8 reviewer feedback file, up to 64 KiB (requires --fix-base)")
	cmd.Flags().Bool("resume", false, "unsupported session resume")
	cmd.Flags().String("resume-session", "", "unsupported session resume")
	_ = cmd.Flags().MarkHidden("resume")
	_ = cmd.Flags().MarkHidden("resume-session")
	cmd.Flags().String("design-cleared-by", "", "who authorised this stored task handoff (adhoc only, requires --design-cleared-reason)")
	cmd.Flags().String("design-cleared-reason", "", "why the design author cannot continue (adhoc only, requires --design-cleared-by)")
	cmd.Flags().String("task-id", "", "task id to dispatch (alternative to the positional task-id)")
	cmd.Flags().String("id", "", "alias for --task-id")
	cmd.Flags().String("output-format", "text", "ad hoc output format: text or one final json object")
	cmd.Flags().String("placement", placement.Default, "pool, adhoc, or a registered placement name")
	cmd.Flags().String("image-selection", "", "optional image reference for a named placement")
	addDispatchString(cmd.Flags(), "stage-range", "adhoc task workflow range ENTRY..END; stops on arrival with outcome=range_completed")
	cmd.Flags().String("admission-key", "", "producer admission key (generated when omitted; returned with run identity)")
	cmd.Flags().String("prompt", "", "freeform input instead of task-id; adhoc stays taskless, pool requires --project-id")
	cmd.Flags().String("prompt-file", "", "read the prompt from PATH, or from stdin with -; adhoc only, mutually exclusive with --prompt")
	cmd.Flags().String("commit-identity", "", "ad hoc Git author and committer as Name <email>, overriding managed.commit_identity for this run")
	cmd.Flags().String("timeout", "", "wall-clock deadline for the whole adhoc run across stages, attempts and gates (positive duration, e.g. 45m). Stage and executor limits still apply per attempt. Cleanup may finish later.")
	cmd.Flags().String("project-id", "", "project for a pool prompt dispatch")
	cmd.Flags().String("executor", "", "executor selected for the run. Required for push-based remote execution. "+dispatch.LocalExecutorSelectionHelp)
	cmd.Flags().String("model", "", "model override; omitted uses the selected engine default")
	cmd.Flags().String("workflow", "", "workflow process name; stored tasks require a resolved workflow")
	cmd.Flags().String("target", "", "Dispatch target. Omit to use the active queue, or use remote for push-based remote execution with workspace upload.")
	cmd.Flags().String("target-root", "", "route to a worker bound to a different project directory (requires worker.allow_cross_directory)")
	cmd.Flags().String("root", "", "source root for adhoc managed provisioning; executor directory for pool")
	cmd.Flags().Bool("force", false, "apply force to stored-task prerequisite policy after workflow resolution; skip automatic selection for taskless ad hoc prompts")
	cmd.Flags().String("provider-options", "", "opaque per-dispatch options forwarded to the dispatch provider, as a JSON object of string values")
	return cmd
}

// selectedTaskID resolves the task selector shared by the positional argument,
// --task-id and its --id alias. Repeated selectors selecting the same task are
// accepted; disagreeing selectors are refused before any dispatch effect.
func selectedTaskID(cmd *cobra.Command, args []string) (string, error) {
	type selector struct {
		source string
		value  string
	}
	selectors := make([]selector, 0, 3)
	if len(args) == 1 {
		if value := strings.TrimSpace(args[0]); value != "" {
			selectors = append(selectors, selector{source: "positional task-id", value: value})
		}
	}
	for _, name := range []string{"task-id", "id"} {
		value, _ := cmd.Flags().GetString(name)
		if value = strings.TrimSpace(value); value != "" {
			selectors = append(selectors, selector{source: "--" + name, value: value})
		}
	}
	if len(selectors) == 0 {
		return "", nil
	}
	for _, candidate := range selectors[1:] {
		if candidate.value != selectors[0].value {
			return "", fmt.Errorf("conflicting task-id selectors: %s=%q and %s=%q differ", selectors[0].source, selectors[0].value, candidate.source, candidate.value)
		}
	}
	return selectors[0].value, nil
}

// dispatchParamsFromFlags builds DispatchParams from the command's flags and the
// optional positional task-id, validating that exactly one of task-id/--prompt
// is supplied before any work is dispatched.
type dispatchCLIParams struct {
	mcp.DispatchParams
	handoff              daemonproto.ClaimHandoff
	fixBase, fixFeedback string
}

func runTimeoutFromFlags(f *pflag.FlagSet) (*time.Duration, error) {
	if !f.Changed("timeout") {
		return nil, nil
	}
	raw, _ := f.GetString("timeout")
	parsed, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil || parsed <= 0 {
		return nil, fmt.Errorf("--timeout must be a positive duration such as 45m, got %q", raw)
	}
	return &parsed, nil
}

func dispatchParamsFromFlags(cmd *cobra.Command, args []string) (dispatchCLIParams, error) {
	taskID, err := selectedTaskID(cmd, args)
	if err != nil {
		return dispatchCLIParams{}, err
	}

	var handoff daemonproto.ClaimHandoff
	flags := cmd.Flags()
	base, feedback, err := fixFlags(flags, taskID)
	if err != nil {
		return dispatchCLIParams{}, err
	}
	if flags.Changed("design-cleared-by") || flags.Changed("design-cleared-reason") {
		actor, _ := flags.GetString("design-cleared-by")
		reason, _ := flags.GetString("design-cleared-reason")
		placement, _ := flags.GetString("placement")
		handoff, err = dispatch.ValidateClaimHandoff(placement, taskID, daemonproto.ClaimHandoff{Actor: actor, Reason: reason})
		if err != nil {
			return dispatchCLIParams{}, err
		}
	}
	adhoc := foregroundPlacement(cmd)
	promptFileName, _ := cmd.Flags().GetString("prompt-file")
	promptFileName = strings.TrimSpace(promptFileName)
	promptFileChanged := cmd.Flags().Changed("prompt-file")
	var commitIdentity config.CommitIdentity
	if cmd.Flags().Changed("commit-identity") {
		if !adhoc {
			return dispatchCLIParams{}, dispatch.RefuseInput(dispatch.ReasonFlagUnsupported, errors.New("--commit-identity requires --placement adhoc"))
		}
		raw, _ := cmd.Flags().GetString("commit-identity")
		parsed, err := config.ParseCommitIdentity(raw)
		if err != nil {
			return dispatchCLIParams{}, fmt.Errorf("--commit-identity: %w", err)
		}
		commitIdentity = parsed
	}
	timeoutChanged := cmd.Flags().Changed("timeout")
	if !adhoc && (promptFileChanged || timeoutChanged) {
		return dispatchCLIParams{}, dispatch.RefuseInput(dispatch.ReasonFlagUnsupported, errors.New("--prompt-file and --timeout require --placement adhoc"))
	}
	if promptFileChanged && cmd.Flags().Changed("prompt") {
		return dispatchCLIParams{}, dispatch.RefuseInput(dispatch.ReasonPromptSourceConflict, errors.New("provide either --prompt or --prompt-file, not both"))
	}
	if promptFileChanged && taskID != "" {
		return dispatchCLIParams{}, dispatch.RefuseInput(dispatch.ReasonPromptSourceConflict, errors.New("provide either a task-id argument or --prompt-file, not both"))
	}

	prompt, _ := cmd.Flags().GetString("prompt")
	prompt = strings.TrimSpace(prompt)
	if promptFileChanged {
		data, err := readPromptSource(cmd, promptFileName)
		if err != nil {
			return dispatchCLIParams{}, err
		}
		prompt = strings.TrimSpace(string(data))
		if prompt == "" {
			return dispatchCLIParams{}, dispatch.RefuseInput(dispatch.ReasonPromptEmpty, fmt.Errorf("--prompt-file %q contained no prompt text", promptFileName))
		}
	} else if len(prompt) > maxPromptBytes {
		return dispatchCLIParams{}, dispatch.RefuseInput(dispatch.ReasonPromptTooLarge, fmt.Errorf("--prompt exceeds the %d-byte prompt limit", maxPromptBytes))
	}

	runTimeout, err := runTimeoutFromFlags(cmd.Flags())
	if err != nil {
		return dispatchCLIParams{}, dispatch.RefuseInput(dispatch.ReasonTimeoutInvalid, err)
	}

	projectID, _ := cmd.Flags().GetString("project-id")
	projectID = strings.TrimSpace(projectID)

	switch {
	case taskID == "" && prompt == "":
		return dispatchCLIParams{}, fmt.Errorf("provide a task-id argument or --prompt to dispatch")
	case taskID != "" && prompt != "":
		return dispatchCLIParams{}, fmt.Errorf("provide either a task-id argument or --prompt, not both")
	case prompt != "" && projectID == "" && !adhoc:
		return dispatchCLIParams{}, fmt.Errorf("--project-id is required when dispatching with --prompt")
	}

	rawProviderOptions, _ := cmd.Flags().GetString("provider-options")
	providerOptions, err := mcp.ParseProviderOptions(strings.TrimSpace(rawProviderOptions))
	if err != nil {
		return dispatchCLIParams{}, fmt.Errorf("invalid --provider-options: %w", err)
	}

	executor, _ := cmd.Flags().GetString("executor")
	model, _ := cmd.Flags().GetString("model")
	workflow, _ := cmd.Flags().GetString("workflow")
	target, _ := cmd.Flags().GetString("target")
	targetRoot, _ := cmd.Flags().GetString("target-root")
	root, _ := cmd.Flags().GetString("root")
	force, _ := cmd.Flags().GetBool("force")
	admissionKey, _ := cmd.Flags().GetString("admission-key")
	selected, _ := cmd.Flags().GetString("placement")
	imageSelection, _ := cmd.Flags().GetString("image-selection")
	admissionKey = strings.TrimSpace(admissionKey)
	if cmd.Flags().Changed("admission-key") && admissionKey == "" {
		return dispatchCLIParams{}, fmt.Errorf("--admission-key must not be blank")
	}

	return dispatchCLIParams{fixBase: base, fixFeedback: feedback, handoff: handoff, DispatchParams: mcp.DispatchParams{
		AdmissionKey:    admissionKey,
		Placement:       selected,
		ImageSelection:  imageSelection,
		TaskID:          taskID,
		Prompt:          prompt,
		ProjectID:       projectID,
		Executor:        strings.TrimSpace(executor),
		Model:           strings.TrimSpace(model),
		Workflow:        strings.TrimSpace(workflow),
		Target:          strings.TrimSpace(target),
		TargetRoot:      strings.TrimSpace(targetRoot),
		Root:            strings.TrimSpace(root),
		Force:           force,
		ProviderOptions: providerOptions,
		RunTimeout:      runTimeout,
		CommitIdentity:  commitIdentity,
	}}, nil
}

// maxPromptBytes bounds every prompt source so a file or stdin brief cannot
// exhaust memory, matching the repository's recurring 1 MiB payload bound.
const maxPromptBytes = 1 << 20

// fixFlags reads local review data once before admission.
func fixFlags(flags *pflag.FlagSet, task string) (string, string, error) {
	if flags.Changed("resume") || flags.Changed("resume-session") {
		return "", "", dispatch.RefuseInput("FIX_RESUME_UNSUPPORTED", errors.New("ad hoc dispatch cannot resume an earlier engine session"))
	}
	if !flags.Changed("fix-base") && !flags.Changed("fix-feedback-file") {
		return "", "", nil
	}
	base, baseOK := singleDispatchValue(flags, "fix-base")
	file, fileOK := singleDispatchValue(flags, "fix-feedback-file")
	placement, _ := flags.GetString("placement")
	if !baseOK || !fileOK || base == "" || task == "" || placement != "adhoc" ||
		flags.Changed("image-selection") || flags.Changed("stage-range") || flags.Changed("prompt") ||
		flags.Changed("prompt-file") || flags.Changed("force") {
		return "", "", dispatch.RefuseInput("FIX_INPUT_INVALID", errors.New("provide one --fix-base and --fix-feedback-file with a stored ad hoc task"))
	}
	bad := dispatch.RefuseInput("FIX_FEEDBACK_INVALID", errors.New("expected a readable regular reviewer feedback file"))
	info, err := os.Stat(file)
	if file == "-" || err != nil || !info.Mode().IsRegular() {
		return "", "", bad
	}
	f, err := os.Open(file)
	if err != nil {
		return "", "", bad
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, dispatch.MaxFixFeedback+1))
	if err != nil {
		return "", "", bad
	}
	in := dispatch.DispatchInput{Placement: placement, EnqueueInput: dispatch.EnqueueInput{TaskID: task}, FixBase: base, FixFeedback: string(data)}
	if err := in.ValidateFix(); err != nil {
		return "", "", err
	}
	return in.FixBase, in.FixFeedback, nil
}

// readPromptSource reads at most maxPromptBytes+1 from a file or stdin.
func readPromptSource(cmd *cobra.Command, source string) ([]byte, error) {
	var reader io.Reader
	if source == "-" {
		reader = cmd.InOrStdin()
	} else {
		file, err := os.Open(source)
		if err != nil {
			return nil, dispatch.RefuseInput(dispatch.ReasonPromptFileUnreadable, fmt.Errorf("read --prompt-file %q: %w", source, err))
		}
		defer func() { _ = file.Close() }()
		reader = file
	}
	data, err := io.ReadAll(io.LimitReader(reader, maxPromptBytes+1))
	if err != nil {
		return nil, dispatch.RefuseInput(dispatch.ReasonPromptFileUnreadable, fmt.Errorf("read prompt source %q: %w", source, err))
	}
	if len(data) > maxPromptBytes {
		return nil, dispatch.RefuseInput(dispatch.ReasonPromptTooLarge, fmt.Errorf("prompt source %q exceeds the %d-byte prompt limit", source, maxPromptBytes))
	}
	return data, nil
}

// runTasksDispatch invokes the shared dispatch seam and renders its result. It
// is a package function (not an inline closure) so the AC test can drive it with
// a real DaemonTool and assert the enqueue->lease round-trip.
func runTasksDispatch(ctx context.Context, out io.Writer, invoker dispatchInvoker, params mcp.DispatchParams) error {
	if invoker == nil {
		return fmt.Errorf("task dispatch unavailable: no dispatch invoker configured")
	}
	if out == nil {
		out = io.Discard
	}
	output, err := invoker.DispatchTask(ctx, params)
	if err != nil {
		if dispatch.PlacementRefusalForDisplay(err) != nil {
			return renderDispatchOutcome(out, dispatch.DispatchOutcome{Placement: params.Placement}, err)
		}
		if _, ok := dispatch.AsWorkflowSelectionRefusal(err); ok {
			outcome, code := classifyDispatch(dispatch.DispatchOutcome{}, err)
			return &DispatchExitError{Outcome: outcome, Code: code, Cause: err}
		}
		if policy := dispatch.DiagnoseAdmissionPolicy(err); policy != nil {
			return errors.New(poolAdmissionRefusalLine(output, policy))
		}
		if output != "" && params.Placement != "" && placement.Named(params.Placement) {
			var expired *daemonproto.WorkspaceAdmissionExpiredError
			var observation *dispatch.PlacementTerminalObservationError
			outcome, cause := "workspace_pending", errors.New("accepted placement workspace upload pending")
			switch {
			case plugin.IsDaemonRestartRequired(err):
				outcome, cause = "restart_required", err
			case errors.As(err, &expired):
				outcome, cause = "workspace_expired", expired
			case errors.As(err, &observation):
				outcome, cause = "terminal_observation_refused", observation
			}
			return &DispatchExitError{Outcome: outcome, Code: 2, Cause: errors.Join(cause, dispatchWriteText(out, output+"\n"))}
		}
		return err
	}
	if params.Placement != "" && placement.Named(params.Placement) {
		var result dispatch.DispatchOutcome
		if json.Unmarshal([]byte(output), &result) == nil {
			if line, ok := result.Terminal.Line(result.RunID); ok {
				return dispatchWriteText(out, line+"\n")
			}
		}
	}
	if strings.TrimSpace(output) != "" {
		_, _ = fmt.Fprintln(out, output)
	}
	return nil
}

func foregroundPlacement(cmd *cobra.Command) bool {
	value, _ := cmd.Flags().GetString("placement")
	return value == "adhoc"
}

func stageRangeFromFlags(cmd *cobra.Command) (*worker.WorkflowRange, error) {
	if !cmd.Flags().Changed("stage-range") {
		return nil, nil
	}
	value, ok := singleDispatchValue(cmd.Flags(), "stage-range")
	if !ok {
		return nil, &worker.RangeError{Reason: "RANGE_SYNTAX_INVALID"}
	}
	parsed, err := worker.ParseWorkflowRange(value)
	if err != nil {
		return nil, err
	}
	if !foregroundPlacement(cmd) {
		return nil, &worker.RangeError{Reason: "RANGE_PLACEMENT_UNSUPPORTED"}
	}
	return &parsed, nil
}

func singleDispatchValue(flags *pflag.FlagSet, name string) (string, bool) {
	f := flags.Lookup(name)
	if f == nil || !f.Changed {
		return "", false
	}
	v, ok := f.Value.(*dispatchStringValue)
	if !ok || len(v.values) != 1 {
		return "", false
	}
	return v.values[0], true
}

func addDispatchString(flags *pflag.FlagSet, name, usage string) {
	v := &dispatchStringValue{}
	flags.Var(v, name, usage)
	v.flag = flags.Lookup(name)
}

// Keep snapshots scalar: collection values recursively quote a snapshot restored
// through Value.Set. Flag.Changed distinguishes a new parse from repeated flags.
type dispatchStringValue struct {
	flag   *pflag.Flag
	values []string
}

func (v *dispatchStringValue) Set(value string) error {
	if v.flag == nil || !v.flag.Changed {
		v.values = v.values[:0]
	}
	v.values = append(v.values, value)
	return nil
}
func (v *dispatchStringValue) String() string {
	if len(v.values) == 0 {
		return ""
	}
	return v.values[len(v.values)-1]
}
func (*dispatchStringValue) Type() string { return "string" }

func runTasksDispatchCommand(cmd *cobra.Command, args []string, supplied ...runtimepath.ProcessInputs) error {
	selected, _ := cmd.Flags().GetString("placement")
	if selected == "adhoc" {
		return runTasksForeground(cmd, args, supplied...)
	}
	if _, err := stageRangeFromFlags(cmd); err != nil {
		return renderDispatchOutcome(cmd.OutOrStdout(), dispatch.DispatchOutcome{Placement: selected}, err)
	}
	if cmd.Flags().Changed("output-format") {
		return fmt.Errorf("--output-format requires --placement adhoc")
	}
	params, err := dispatchParamsFromFlags(cmd, args)
	if err != nil {
		return err
	}
	invoker, err := tasksDispatchInvokerFactory()
	if err != nil {
		return err
	}
	return runTasksDispatch(cmd.Context(), cmd.OutOrStdout(), invoker, params.DispatchParams)
}
