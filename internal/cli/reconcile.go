package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/reconcile"
	"wefthq.dev/weft/internal/daemon/reconciliation"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

var reconcileCmd = &cobra.Command{
	Use:   "reconcile --kind KIND --id ID --target STATE",
	Short: "Show the next transition's gates and runtime gaps (report-only)",
	Long: `Show the next transition's gates and runtime gaps (report-only).
Changes no entity, run or lease. Advice is never executed and grants no permission.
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
	req := reconcile.Request{Entity: entity.Ref{Kind: entity.Kind(get("kind")), ID: get("id")}, Target: get("target")}
	source := reconciliation.Source{Root: projectRoot(), Inputs: inputs, Now: time.Now}
	if err := validateIssuerJournalScope(source.JournalPath()); err != nil {
		return err
	}
	report, err := cliApp.Reconcile(cmd.Context(), req, source)
	if err != nil {
		return err
	}
	if reconcileJSON(cmd) {
		err = json.NewEncoder(cmd.OutOrStdout()).Encode(report)
	} else {
		err = writeReconcileText(cmd.OutOrStdout(), report)
	}
	if err != nil {
		return &reconcileExit{err, 1}
	}
	for _, i := range report.Items {
		if i.Source == "gate" && i.Kind == "not_evaluated" && i.Reason != "expensive" && i.Reason != "evaluation_skipped" {
			return &reconcileExit{errors.New("gate observation incomplete, inspect the report"), 2}
		}
	}
	return nil
}

func writeReconcileText(w io.Writer, r *reconcile.Report) error {
	escape := func(v string) string { q := strconv.Quote(v); return q[1 : len(q)-1] }
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s   current %s   target %s", escape(string(r.Entity.Kind)), escape(r.Entity.ID), escape(r.Current), escape(r.Target))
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
		fmt.Fprintf(&b, "   %s → %s", escape(r.Next.From), escape(r.Next.To))
	}
	fmt.Fprintf(&b, "   %d findings, %d not evaluated\n", len(r.Items)-unobserved, unobserved)
	if r.Next == nil {
		b.WriteString("Already at target\n")
	} else if gates == 0 {
		b.WriteString("No gate findings on this edge\n")
	}
	for _, i := range r.Items {
		if i.Source == "gate" {
			fmt.Fprintf(&b, "%s[%d]", escape(i.Gate), i.BindingIndex)
		} else {
			fmt.Fprintf(&b, "run %s", escape(i.RunID))
		}
		for _, v := range []string{i.Kind, i.Reason, i.Severity, i.Description, i.Diagnostic} {
			if v != "" {
				fmt.Fprintf(&b, "   %s", escape(v))
			}
		}
		if a := i.Remedy; a.Valid() {
			fmt.Fprintf(&b, "   [%s] %s", a.RequiredAuthority, escape(a.Command))
		}
		b.WriteByte('\n')
	}
	_, err := io.WriteString(w, b.String())
	return err
}
