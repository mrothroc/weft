package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/reconcile"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/reconciliation"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

var reconcileCmd = &cobra.Command{
	Use:   "reconcile --kind KIND --id ID --target STATE",
	Short: "Show gates and runtime gaps (report-only by default)",
	Long: `Show the next transition's gates and runtime gaps (report-only by default).
By default changes no entity, run or lease. Advice is never executed.
With --apply, one plugin must own daemon and storage and support runtime
reconciliation and actions. A local owner such as weft-local or an authenticated
cloud-trusted owner can declare ready tasks. Dispatch runs synchronously
on the calling host through ad hoc placement, even with remote enqueue.
Inspect each run ID and admission key. For an in-progress weft-local release, run
  weft reconcile --kind release --id RID --target deployed --apply
Apply exits 0 for all performed or empty, 2 for skips including confirmed
replays, 1 for any failure. Independent placement failures do not stop the batch.
Report-only exits:
Exit 0 includes findings, expensive checks, explicit skips and runtime uncertainty.
Exit 2 retains the report when a gate could not be evaluated due to error.
Exit 1 indicates refusal or operational failure.`,
	Args: cobra.NoArgs, RunE: unboundInvocation,
	// A teardown failure follows a completed report. Never render a second object.
	PersistentPostRunE: func(cmd *cobra.Command, args []string) error {
		if err := closeApp(cmd, args); err != nil {
			return &reconcileExit{err, 1}
		}
		return nil
	},
}

func init() {
	f := reconcileCmd.Flags()
	f.String("kind", "", "entity kind")
	f.String("id", "", "opaque entity identifier")
	f.String("target", "", "target process state")
	f.String("output-format", "text", "text or json")
	f.Bool("apply", false, "dispatch owner-declared ready subjects through ad hoc placement")
	f.String("executor", "", "executor for each --apply run. "+dispatch.LocalExecutorSelectionHelp)
	f.String("model", "", "override the selected engine's model for --apply, including when using the default executor")
	f.String("timeout", "", "wall-clock limit per --apply run across stages, attempts and gates (positive duration, e.g. 45m)")
	f.Bool("json", false, "shorthand for --output-format json")
	rootCmd.AddCommand(reconcileCmd)
}

type reconcileExit struct {
	error
	code int
}

func (e *reconcileExit) ExitCode() int { return e.code }

func reconcileJSON(cmd *cobra.Command) bool {
	short, _ := cmd.Flags().GetBool("json")
	format, _ := cmd.Flags().GetString("output-format")
	return short || format == "json"
}

func reconcileFailure(cmd *cobra.Command, err error) error {
	var rendered *reconcileExit
	if errors.As(err, &rendered) {
		return err
	}
	var refusal *reconcile.Refusal
	if !errors.As(err, &refusal) {
		refusal = &reconcile.Refusal{Reason: "invalid_request", Diagnostic: "check arguments, project and provider startup", Cause: err}
	}
	if reconcileJSON(cmd) {
		if e := json.NewEncoder(cmd.OutOrStdout()).Encode(struct {
			Version int    `json:"version"`
			Status  string `json:"status"`
			*reconcile.Refusal
		}{1, "refused", refusal}); e != nil {
			return e
		}
	}
	return err
}

func runReconcile(cmd *cobra.Command, inputs runtimepath.Inputs) error {
	f := cmd.Flags()
	get := func(key string) string { v, _ := f.GetString(key); return v }
	format := get("output-format")
	if format != "text" && format != "json" || f.Changed("output-format") && format == "text" && reconcileJSON(cmd) {
		return errors.New("choose text or json")
	}
	submit, err := reconcileSubmitter(cmd, submitReconcile)
	if err != nil {
		return err
	}
	req := reconcile.Request{Entity: entity.Ref{Kind: entity.Kind(get("kind")), ID: get("id")}, Target: get("target")}
	source := reconciliation.Source{Root: projectRoot(), Inputs: inputs, Now: time.Now}
	if err := validateIssuerJournalScope(source.JournalPath()); err != nil {
		return err
	}
	ctx := cmd.Context()
	if submit != nil {
		var cancel context.CancelFunc
		ctx, cancel = signal.NotifyContext(ctx, os.Interrupt)
		defer cancel()
	}
	report, actionErr := cliApp.Reconcile(ctx, req, source, submit)
	if report == nil {
		return actionErr
	}
	return renderReconciliation(cmd, report, actionErr)
}

// A nil submitter keeps observation read-only. For apply, bind only the
// requested overrides and leave default selection to each dispatch.
func reconcileSubmitter(cmd *cobra.Command, submit reconciliation.Submit) (reconciliation.Submit, error) {
	f := cmd.Flags()
	if apply, _ := f.GetBool("apply"); !apply {
		for _, name := range []string{"executor", "model", "timeout"} {
			if f.Changed(name) {
				return nil, &reconcile.Refusal{Reason: "invalid_request", Diagnostic: "--" + name + " requires --apply"}
			}
		}
		return nil, nil
	}
	engine, _ := f.GetString("executor")
	model, _ := f.GetString("model")
	engine, model = strings.TrimSpace(engine), strings.TrimSpace(model)
	timeout, err := runTimeoutFromFlags(f)
	if err != nil {
		return nil, &reconcile.Refusal{Reason: "invalid_request", Diagnostic: err.Error()}
	}
	if engine == "" && model == "" && timeout == nil {
		return submit, nil
	}
	return func(ctx context.Context, in dispatch.DispatchInput) (dispatch.DispatchOutcome, error) {
		if engine != "" {
			in.Executor = engine
		}
		if model != "" {
			in.Model = model
		}
		if timeout != nil {
			d := *timeout
			in.RunTimeout = &d
		}
		return submit(ctx, in)
	}, nil
}

func submitReconcile(ctx context.Context, input dispatch.DispatchInput) (dispatch.DispatchOutcome, error) {
	service := cliApp.DaemonTool().ForegroundDispatchService(nil)
	if service == nil {
		return dispatch.DispatchOutcome{}, errors.New("dispatch service unavailable")
	}
	return service.Dispatch(ctx, input)
}

func renderReconciliation(cmd *cobra.Command, report *reconciliation.Result, actionErr error) error {
	var err error
	if reconcileJSON(cmd) {
		err = json.NewEncoder(cmd.OutOrStdout()).Encode(report)
	} else {
		err = writeReconcileText(cmd.OutOrStdout(), report.Report)
		if err == nil && report.Actions != nil {
			for _, a := range *report.Actions {
				name := "finding"
				if a.Subject != nil {
					name = string(a.Subject.Kind) + " " + a.Subject.ID
				}
				_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s   %s   %s", escaped(name), a.Status, escaped(a.Reason))
				if err != nil {
					break
				}
				line := ""
				if a.RunID != "" {
					line += " run_id=" + escaped(a.RunID)
				}
				if a.AdmissionKey != "" {
					line += " admission_key=" + escaped(a.AdmissionKey)
				}
				if a.Diagnostic != "" {
					line += " " + escaped(a.Diagnostic)
				}
				if _, err = fmt.Fprintln(cmd.OutOrStdout(), line); err != nil {
					break
				}
			}
		}
	}
	if err != nil {
		return &reconcileExit{err, 1}
	}
	if actionErr != nil {
		return &reconcileExit{actionErr, 1}
	}
	if report.Actions != nil {
		skipped := false
		for _, a := range *report.Actions {
			switch a.Status {
			case reconcile.Performed:
			case reconcile.Skipped:
				skipped = true
			default:
				return &reconcileExit{errors.New("action incomplete, inspect the report"), 1}
			}
		}
		if skipped {
			return &reconcileExit{errors.New("some actions skipped, inspect the report"), 2}
		}
		return nil
	}
	for _, i := range report.Items {
		if i.Source == "gate" && i.Kind == "not_evaluated" && i.Reason != "expensive" && i.Reason != "evaluation_skipped" {
			return &reconcileExit{errors.New("gate observation incomplete, inspect the report"), 2}
		}
	}
	return nil
}

func escaped(v string) string {
	var b strings.Builder
	for i := 0; i < len(v); {
		r, size := utf8.DecodeRuneInString(v[i:])
		if r == utf8.RuneError && size == 1 {
			fmt.Fprintf(&b, "\\x%02x", v[i])
			i++
			continue
		}
		if r == '"' {
			b.WriteByte('"')
		} else if r == '\\' || !strconv.IsPrint(r) {
			q := strconv.QuoteRune(r)
			b.WriteString(q[1 : len(q)-1])
		} else {
			b.WriteRune(r)
		}
		i += size
	}
	return b.String()
}
func writeReconcileText(w io.Writer, r *reconcile.Report) error {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s   current %s   target %s", escaped(string(r.Entity.Kind)), escaped(r.Entity.ID), escaped(r.Current), escaped(r.Target))
	gates, unobserved := 0, 0
	for _, i := range r.Items {
		if i.Source == "gate" {
			gates++
		}
		if i.Kind == "not_evaluated" {
			unobserved++
		}
	}
	if r.Next != nil {
		fmt.Fprintf(&b, "   %s → %s", escaped(r.Next.From), escaped(r.Next.To))
	}
	fmt.Fprintf(&b, "   %d findings, %d not evaluated\n", len(r.Items)-unobserved, unobserved)
	if r.Next == nil {
		b.WriteString("Already at target\n")
	} else if gates == 0 {
		b.WriteString("No gate findings on this edge\n")
	}
	for _, i := range r.Items {
		if i.Source == "gate" {
			fmt.Fprintf(&b, "%s[%d]", escaped(i.Gate), i.BindingIndex)
		} else {
			fmt.Fprintf(&b, "run %s", escaped(i.RunID))
		}
		for _, v := range []string{i.Kind, i.Reason, i.Severity, i.Description, i.Diagnostic} {
			if v != "" {
				fmt.Fprintf(&b, "   %s", escaped(v))
			}
		}
		if a := i.Remedy; a.Valid() {
			fmt.Fprintf(&b, "   [%s] %s", a.RequiredAuthority, escaped(a.Command))
		}
		b.WriteByte('\n')
	}
	_, err := io.WriteString(w, b.String())
	return err
}
