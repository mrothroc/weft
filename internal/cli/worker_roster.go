package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/cli/pluginproxy"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/worker/roster"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
	"wefthq.dev/weft/internal/workerlabels"
)

// capabilityWorkerFleet enables merging the selected daemon's fleet with the
// local roster. The manifest gates the read without probing for the method.
const capabilityWorkerFleet = "daemon:worker-fleet"

var workerFleetAdvertised = func() bool {
	return clusterCapabilities(projectRoot())[capabilityWorkerFleet]
}

// fleetRosterProvider fetches the remote fleet as roster rows. It is a package var so
// tests can inject a fake fleet source; production is defaultFleetRosterProvider,
// which reuses the operator worker_list daemon client.
var fleetRosterProvider = defaultFleetRosterProvider

// defaultFleetRosterProvider queries the remote fleet over the existing operator
// worker_list daemon client and maps each worker to a roster Row whose LOCATION
// is derived from its taxonomy labels (never the worker_id). Rows with an
// empty/whitespace worker_id are skipped so the merged table never shows a
// blank/junk row.
func defaultFleetRosterProvider(ctx context.Context) ([]roster.Row, error) {
	items, err := operatorListWorkers(ctx)
	if err != nil {
		return nil, err
	}
	thisHost := workerlabels.Hostname()
	rows := make([]roster.Row, 0, len(items))
	for _, it := range items {
		if strings.TrimSpace(it.WorkerID) == "" {
			continue
		}
		rows = append(rows, roster.FleetRow(it.WorkerID, it.Labels, it.Status, thisHost))
	}
	return rows, nil
}

// workerListJSONOutputs holds each worker-list command's registered
// output-format parser. bind rewires the command handler to the
// invocation-captured inputs while reusing the parser registered for THAT
// command, so a test-constructed command cannot shadow the production one.
var workerListJSONOutputs = map[*cobra.Command]func() (bool, error){}

func newWorkerListCommand(supplied ...runtimepath.Inputs) *cobra.Command {
	inputs := runtimepath.Inputs{}
	if len(supplied) > 0 {
		inputs = supplied[0]
	}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List workers and their evidence levels",
		Long: "List the local worker pool and merge any fleet reported by the selected daemon. " +
			"Local liveness uses the runtime registry (WEFT_RUNTIME_DIR, default ~/.weft/runtime) " +
			"and checks the recorded process identity. EVIDENCE distinguishes local checks from fleet reports.",
		Args: cobra.NoArgs,
	}
	jsonOutput := pluginproxy.RegisterListOutputFormatFlag(cmd)
	workerListJSONOutputs[cmd] = jsonOutput
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		asJSON, err := jsonOutput()
		if err != nil {
			return err
		}
		return runWorkerListRoster(cmd, asJSON, inputs)
	}
	return cmd
}

// renderRoster writes the roster as an aligned table. Every cell is sanitized
// first: worker IDs are only path-safe by construction (runtimeregistry
// validation), so a hand-edited entry could still carry a tab/newline/control
// byte that would spoof the column layout.
func renderRoster(out io.Writer, rows []roster.Row) error {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(w, "WORKER\tLOCATION\tMODE\tSTATE\tSHAPE\tEVIDENCE\tLAST LEASE LOSS"); err != nil {
		return err
	}
	for _, r := range rows {
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			sanitizeCell(r.WorkerID),
			sanitizeCell(r.Location),
			sanitizeCell(r.Mode),
			sanitizeCell(r.State),
			sanitizeCell(r.Shape),
			sanitizeCell(string(r.EvidenceLevel)),
			sanitizeCell(rosterLoss(r.LastLeaseLoss)),
		); err != nil {
			return err
		}
	}
	return w.Flush()
}

// sanitizeCell replaces tab, newline, carriage-return, and any other control
// rune with the Unicode replacement character so a crafted registry entry
// cannot inject column separators or ANSI escapes into the rendered table.
func sanitizeCell(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' || r == '\r' || unicode.IsControl(r) {
			return '�'
		}
		return r
	}, s)
}

// newRuntimeRegistryForRoster opens the invocation-captured runtime registry for
// `worker list`. Overridable so tests can observe the exact registry the roster
// builds without touching the real ~/.weft.
var newRuntimeRegistryForRoster = func(inputs runtimepath.Inputs) (*runtimeregistry.Registry, error) {
	return runtimeregistry.NewWithInputs(inputs)
}

// runWorkerListRoster merges the observed local roster with the selected
// daemon's fleet when advertised, then reads any declared drain diagnostics. The
// registry is built from the invocation-captured inputs, never ambiently.
func runWorkerListRoster(cmd *cobra.Command, asJSON bool, inputs runtimepath.Inputs) error {
	ctx := cmd.Context()
	if ctx == nil {
		// Direct command-body callers bypass Cobra ExecuteC, which normally
		// installs this default. Preserve an executed command's real context.
		ctx = context.Background()
		cmd.SetContext(ctx)
	}
	reg, err := newRuntimeRegistryForRoster(inputs)
	if err != nil {
		return fmt.Errorf("open worker runtime registry: %w", err)
	}
	entries, err := reg.List()
	if err != nil {
		return fmt.Errorf("list worker runtime entries: %w", err)
	}
	rows := roster.Build(entries)

	if workerFleetAdvertised() {
		fleetRows, ferr := fleetRosterProvider(ctx)
		if ferr != nil {
			// Degrade honestly: the local pool is still shown, but we surface
			// the fleet failure to stderr rather than silently implying the
			// fleet is empty (or hard-failing and hiding the local pool).
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "warning: worker fleet unavailable: %v\n", ferr)
		} else {
			rows = roster.Merge(rows, fleetRows)
		}
	}

	var detail host.WorkerListResult
	if processDrainListingAdvertised() {
		detail, err = processDrainWorkerList(ctx)
		if err != nil {
			return err
		}
	}
	if err := warnProcessDrainListingDiagnostics(cmd.ErrOrStderr(), detail); err != nil {
		return err
	}
	detail = normalizeProcessDrainListing(entries, detail)
	holds, err := coreProcessHolds(ctx, projectRoot())
	if err != nil {
		return fmt.Errorf("list core pool process holds: %w", err)
	}
	detail = mergeCoreProcessHolds(detail, holds)
	detail = includeRosterDrainModes(detail, rows)
	if asJSON {
		return json.NewEncoder(cmd.OutOrStdout()).Encode(projectWorkerList(detail, rows))
	}
	if len(rows) == 0 {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "no local workers in runtime root %q\n", reg.RuntimeRoot()); err != nil {
			return err
		}
	}
	if err := renderRoster(cmd.OutOrStdout(), rows); err != nil {
		return err
	}
	return renderProcessDrainListing(cmd.OutOrStdout(), detail)
}

// Fleet-only rows without diagnostic detail retain the legacy mode marker in
// both renderings.
func includeRosterDrainModes(detail host.WorkerListResult, rows []roster.Row) host.WorkerListResult {
	known := make(map[string]bool, len(detail.Workers))
	for _, item := range detail.Workers {
		known[item.WorkerID] = true
	}
	for _, row := range rows {
		if !known[row.WorkerID] {
			detail.Workers = append(detail.Workers, host.WorkerListItem{
				WorkerID: row.WorkerID, ProcessDrainMode: "legacy_unproven",
			})
			known[row.WorkerID] = true
		}
	}
	return detail
}

type workerListOutput struct {
	ObservedAt *time.Time             `json:"observed_at,omitempty"`
	Workers    []workerListOutputItem `json:"workers"`
}

type workerListOutputItem struct {
	host.WorkerListItem
	Location      string               `json:"location,omitempty"`
	EvidenceLevel roster.EvidenceLevel `json:"evidence_level,omitempty"`
}

func projectWorkerList(detail host.WorkerListResult, rows []roster.Row) workerListOutput {
	byID := make(map[string]roster.Row, len(rows))
	for _, row := range rows {
		byID[row.WorkerID] = row
	}
	out := workerListOutput{
		ObservedAt: detail.ObservedAt,
		Workers:    make([]workerListOutputItem, 0, len(detail.Workers)),
	}
	for _, item := range detail.Workers {
		// Only the winning roster row can supply a worker verdict. A diagnostic
		// record can outlive that row and still carry its own drain state.
		row := byID[item.WorkerID]
		item.Status = row.State
		out.Workers = append(out.Workers, workerListOutputItem{
			WorkerListItem: item,
			Location:       row.Location,
			EvidenceLevel:  row.EvidenceLevel,
		})
	}
	return out
}

func rosterLoss(loss *runtimeregistry.LeaseLossRecord) string {
	if loss == nil {
		return "-"
	}
	return fmt.Sprintf("%s task=%s execution=%s lease=%s generation=%s cleanup=%s", loss.Reason, loss.TaskID, loss.ExecutionID, loss.LeaseID, loss.LeaseGeneration, loss.CleanupState)
}
