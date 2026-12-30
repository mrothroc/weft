package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/adhocstate"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func init() {
	for _, name := range []string{"recovery-list", "recovery-reclaim"} {
		cmd := &cobra.Command{Use: name, Args: cobra.NoArgs, RunE: unboundInvocation}
		// Host-only operator read/recovery, independent of plugin App boot.
		cmd.PersistentPreRunE = func(*cobra.Command, []string) error { return nil }
		cmd.Flags().String("root", "", "source checkout (defaults to the current project)")
		if name == "recovery-list" {
			cmd.Short = "Reconcile verified late completions and list retained workspaces and recovery guidance"
			cmd.Flags().Int("walk-limit", 100000, "maximum entries measured per workspace; incomplete sizes are marked partial")
		} else {
			cmd.Short = "Reclaim one retained ad hoc workspace after recovery"
			cmd.Use = name + " <workspace-id>"
			cmd.Args = cobra.ExactArgs(1)
			cmd.Flags().String("expected-record", "", "record digest from recovery-list")
			cmd.Flags().Bool("discard", false, "explicitly discard this workspace after recovering any needed files")
		}
		workspaceCmd.AddCommand(cmd)
	}
	workspaceCmd.AddCommand(newWorkspaceDiscardCommand())
}

func isWorkspaceRecoveryCommand(cmd *cobra.Command) bool {
	return cmd != nil && cmd.Parent() == workspaceCmd && (cmd.Name() == "recovery-list" || cmd.Name() == "recovery-reclaim" || cmd.Name() == "recovery-discard" || cmd == workspaceResultBranchCmd)
}

func requireRecoveryOperator(inputs runtimepath.ProcessInputs, operation string) error {
	if credential, _ := inputs.LookupEnv("WEFT_WORKER_CREDENTIAL"); credential != "" {
		return fmt.Errorf("%s requires local operator process credentials", operation)
	}
	return nil
}

type workspaceRecoveryEntry struct {
	WorkspaceID     string  `json:"workspace_id"`
	RunID           string  `json:"run_id"`
	Stage           string  `json:"stage"`
	Root            string  `json:"root"`
	RecordDigest    string  `json:"record_digest"`
	AllocatedBytes  int64   `json:"allocated_bytes"`
	SizeComplete    bool    `json:"size_complete"`
	AgeSeconds      float64 `json:"age_seconds"`
	Reclaimable     bool    `json:"reclaimable"`
	Discardable     bool    `json:"discardable,omitempty"`
	DiscardRefusal  string  `json:"discard_refusal,omitempty"`
	Reason          string  `json:"reason,omitempty"`
	Branch          string  `json:"branch,omitempty"`
	LeaseGeneration string  `json:"lease_generation,omitempty"`
	RuntimeLocator  string  `json:"runtime_locator"`
	Disposition     string  `json:"disposition,omitempty"`
	RecoveryCause   string  `json:"recovery_cause,omitempty"`
	EffectStatus    string  `json:"external_effect_status,omitempty"`
	EntryClosed     bool    `json:"entry_closed,omitempty"`
	InventoryStatus string  `json:"inventory_status"`
	InventoryIssue  string  `json:"inventory_issue,omitempty"`
	ResultReference any     `json:"result_reference,omitempty"`

	LeaseBranchRetentionReason executor.LeaseBranchRetentionReason `json:"lease_branch_retention_reason,omitempty"`
}

func workspaceRecoverySource(cmd *cobra.Command) (string, error) {
	root, _ := cmd.Flags().GetString("root")
	if root == "" {
		root = projectRoot()
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	root, err = executor.CanonicalWorktreePath(abs)
	if err != nil {
		return "", err
	}
	return filepath.FromSlash(root), nil
}

func workspaceRecoveryScopeWithInputs(cmd *cobra.Command, inputs runtimepath.Inputs) (string, runtimepath.Layout, error) {
	root, err := workspaceRecoverySource(cmd)
	if err != nil {
		return "", runtimepath.Layout{}, err
	}
	layout, err := inputs.Layout()
	return root, layout, err
}

// workspaceRecoveryAuthority is the recovery commands' one admission-store
// producer: it locates the existing ad hoc authority for the source.
func workspaceRecoveryAuthority(ctx context.Context, source string, layout runtimepath.Layout, inputs runtimepath.Inputs) (string, *admissionstore.Store, adhoclease.Config, error) {
	state, err := adhocstate.Resolve(ctx, inputs, source)
	if err != nil {
		return "", nil, adhoclease.Config{}, err
	}
	path := filepath.Join(state.StoreRoot, storepaths.DirName, storepaths.DaemonDBFileName)
	journal := admissionstore.New(path)
	cfg, err := journal.ExistingAdhocConfig(ctx, layout, inputs)
	return path, journal, cfg, err
}

func openWorkspaceRecoveryAttachment(ctx context.Context, source string, layout runtimepath.Layout, inputs runtimepath.Inputs) (*adhoclease.EffectAttachment, error) {
	path, _, cfg, err := workspaceRecoveryAuthority(ctx, source, layout, inputs)
	if err != nil {
		return nil, err
	}
	return adhoclease.OpenEffectAttachment(ctx, path, layout, cfg.IssuerDirectory)
}

const bindingAuthorityUnavailable = "binding authority unavailable: use the original source and runtime"

// bindingScan is the retained-binding scan's outcome. A failed scan names the step
// that failed and a fixed sentence for it; the raw cause, which can carry paths and
// driver text, is only logged.
type bindingScan struct {
	State  string
	Step   string
	Detail string
	Rows   []adhoclease.BindingRecoveryEntry
}

var bindingScanDetails = map[string]string{
	"journal_scope":    "the source's daemon journal is not a private regular file in this checkout",
	"authority_config": "the ad hoc authority configuration could not be read from the source's daemon journal or the runtime's authority root",
	"inventory_read":   "the issuer opened but its retained binding inventory could not be read",
}

func failedBindingScan(ctx context.Context, step, detail string, cause error) bindingScan {
	slog.DebugContext(ctx, "retained binding scan failed", "step", step, "error", cause)
	if detail == "" {
		detail = bindingScanDetails[step]
	}
	return bindingScan{State: "unavailable", Step: step, Detail: detail, Rows: []adhoclease.BindingRecoveryEntry{}}
}

func scanRetainedBindings(ctx context.Context, source string, layout runtimepath.Layout, inputs runtimepath.Inputs) bindingScan {
	state, resolveErr := adhocstate.Resolve(ctx, inputs, source)
	if resolveErr != nil {
		return failedBindingScan(ctx, "journal_scope", "", resolveErr)
	}
	if err := validateIssuerJournalScope(filepath.Join(state.StoreRoot, storepaths.DirName, storepaths.DaemonDBFileName)); err != nil {
		return failedBindingScan(ctx, "journal_scope", "", err)
	}
	_, journal, cfg, err := workspaceRecoveryAuthority(ctx, source, layout, inputs)
	if errors.Is(err, admissionstore.ErrNotFound) {
		return bindingScan{State: "no_authority", Rows: []adhoclease.BindingRecoveryEntry{}}
	}
	if err != nil {
		return failedBindingScan(ctx, "authority_config", "", err)
	}
	reader, err := adhoclease.OpenExistingIssuer(ctx, cfg)
	if err != nil {
		return failedBindingScan(ctx, "issuer_open", issuerOpenDetail(ctx, journal, cfg.IssuerDirectory), err)
	}
	rows, err := reader.RetainedBindings(ctx, source)
	if err = errors.Join(err, reader.Close()); err != nil {
		return failedBindingScan(ctx, "inventory_read", "", err)
	}
	return bindingScan{State: "complete", Rows: rows}
}

// issuerOpenDetail names the issuer directory tried and, when the store recorded a
// different authority root that passes validation, the setting that reaches it.
func issuerOpenDetail(ctx context.Context, journal *admissionstore.Store, issuer string) string {
	quote := func(value string) string {
		encoded, _ := json.Marshal(value) // A string has no unsupported JSON values.
		return string(encoded)
	}
	tried, digest := filepath.Dir(issuer), filepath.Base(issuer)
	detail := "the issuer directory " + quote(issuer) + " could not be opened under the authority root tried"
	recorded, ok, err := journal.RecordedAuthorityRoot(ctx)
	switch {
	case err != nil:
		return detail + "; the store's recorded authority root is unreadable; the issuer digest is " + digest
	case !ok:
		return detail + "; authority root not recorded by this store; look for issuer directory " + digest + " under the run's authority root and set WEFT_ADHOC_AUTHORITY_ROOT to that root"
	case recorded == tried:
		return detail + "; it is the root recorded by the store"
	case adhoclease.CheckRecordedAuthorityRoot(recorded) != nil:
		return detail + "; recorded root rejected; the issuer digest is " + digest
	}
	return detail + "; the authority root recorded by the store is " + quote(recorded) + ": rerun with WEFT_ADHOC_AUTHORITY_ROOT set to it"
}

func runWorkspaceRecoveryList(cmd *cobra.Command, _ []string, inputs runtimepath.ProcessInputs) (err error) {
	if err := requireRecoveryOperator(inputs, "recovery-list"); err != nil {
		return err
	}
	source, err := workspaceRecoverySource(cmd)
	if err != nil {
		return err
	}
	limit, _ := cmd.Flags().GetInt("walk-limit")
	if limit <= 0 || limit > 1000000 {
		return errors.New("--walk-limit must be between 1 and 1000000")
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
	defer cancel()
	finish, err := maintenance.EnterHost(ctx, source)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, finish()) }()
	holdScan := scanWorkspaceRecoveryHolds(ctx, source, inputs.Paths)
	if holdScan.RestartRequired != nil {
		return holdScan.RestartRequired
	}
	if holdScan.Detail == workspaceHoldInspectionTimeoutDetail {
		cmd.PrintErrf("provider hold scan %s (%s)\n", holdScan.State, holdScan.Detail)
	}
	var authority *adhoclease.EffectAttachment
	var authorityErr error
	var opened bool
	defer func() {
		if authority != nil {
			_ = authority.Close()
		}
	}()
	result := struct {
		Source            string                            `json:"source"`
		Entries           []workspaceRecoveryEntry          `json:"entries"`
		BindingScan       string                            `json:"binding_scan"`
		BindingScanReason string                            `json:"binding_scan_reason,omitempty"`
		BindingScanStep   string                            `json:"binding_scan_step,omitempty"`
		BindingScanDetail string                            `json:"binding_scan_detail,omitempty"`
		RetainedBindings  []adhoclease.BindingRecoveryEntry `json:"retained_bindings"`
		HoldScan          string                            `json:"hold_scan"`
		HoldScanDetail    string                            `json:"hold_scan_detail,omitempty"`
		HeldExecutions    []workspaceRecoveryHold           `json:"held_executions"`
		InventoryGaps     []workspaceInventoryGap           `json:"inventory_gaps"`
	}{Source: source, Entries: []workspaceRecoveryEntry{}, HoldScan: holdScan.State, HoldScanDetail: holdScan.Detail, HeldExecutions: holdScan.Rows, InventoryGaps: []workspaceInventoryGap{}}
	layout, layoutErr := inputs.Paths.Layout()
	current := ""
	var scan bindingScan
	if layoutErr == nil {
		current = layout.Workspaces()
		scan = scanRetainedBindings(ctx, source, layout, inputs.Paths)
		if scan.State == "complete" && len(scan.Rows) > 0 && !explicitDBSelection() {
			state, e := adhocstate.Resolve(ctx, inputs.Paths, source)
			if e != nil {
				return e
			}
			deadline, _ := ctx.Deadline()
			probe, stop := context.WithTimeout(ctx, min(5*time.Second, time.Until(deadline)-time.Second))
			defer stop()
			for _, row := range scan.Rows {
				if probe.Err() != nil {
					break
				}
				if row.AuditID != nil {
					continue
				}
				if e = dispatch.ReconcileLateComplete(probe, inputs.Paths, source, state.StoreRoot, row.Run, app.OpenAdhocRecoverySession); e != nil && !errors.Is(e, context.DeadlineExceeded) {
					return e
				}
			}
			stop()
			scan = scanRetainedBindings(ctx, source, layout, inputs.Paths)
		}
	} else {
		scan = failedBindingScan(ctx, "authority_config", "", layoutErr)
		result.InventoryGaps = append(result.InventoryGaps, workspaceInventoryGap{Reason: "runtime_locator_unavailable"})
	}
	result.BindingScan, result.RetainedBindings = scan.State, scan.Rows
	if scan.State == "unavailable" {
		result.BindingScanReason, result.BindingScanStep, result.BindingScanDetail = bindingAuthorityUnavailable, scan.Step, scan.Detail
	}
	for _, origin := range recoveryInventoryOrigins(ctx, holdScan.Rows, current) {
		entries, readErr := executor.InspectManagedWorktrees(ctx, origin, source)
		if readErr != nil {
			slog.DebugContext(ctx, "managed workspace inventory unavailable", "error", readErr)
			result.InventoryGaps = append(result.InventoryGaps, workspaceInventoryGap{RuntimeLocator: origin, Reason: "runtime_locator_unavailable"})
		}
		for _, entry := range entries {
			row := workspaceRecoveryEntry{WorkspaceID: entry.SlotID, Root: entry.RootDir, RuntimeLocator: origin, Stage: "unavailable", Reason: "unknown or pool workspace", InventoryStatus: "complete"}
			if r := entry.Record; r != nil {
				row.WorkspaceID = r.WorkspaceID
				row.RunID = r.RunID
				row.Branch, row.LeaseGeneration = r.Branch, r.LeaseGeneration
				row.Disposition, row.RecoveryCause, row.EntryClosed = r.RecoveryDisposition, r.RecoveryCause, r.EntryClosed
				row.LeaseBranchRetentionReason = r.LeaseBranchRetentionReason
				if r.ExternalEffect != nil {
					row.EffectStatus = r.ExternalEffect.Status
				}
				holdReason := recordWorkspaceRecoveryHold(holdScan.Rows, r, origin, entry.Issue, origin == current)
				row.RecordDigest = executor.ManagedWorktreeRecordDigest(*r)
				row.AgeSeconds = time.Since(r.CreatedAt).Seconds()
				if row.AgeSeconds < 0 {
					row.AgeSeconds = 0
				}
				if entry.Err == nil {
					row.AllocatedBytes, row.SizeComplete = executor.MeasureWorkspaceAllocation(ctx, entry.RootDir, limit)
					if ref, err := executor.InspectRetainedSnapshot(ctx, *r); err == nil && ref != nil {
						row.ResultReference = executor.SnapshotResultReference(*ref)
					}
				}
				if r.RecoveryDisposition == executor.WorktreeInspectionOnly {
					row.Reason = workspaceInspectionReason(entry).Error()
				}
				switch {
				case holdReason != "":
					row.Reason = holdReason
				case r.ExternalEffectHeld():
					row.Reason = "external effect inspection hold"
				case entry.Err == nil && origin == current:
					if !opened {
						authority, authorityErr = openWorkspaceRecoveryAttachment(ctx, source, layout, inputs.Paths)
						opened = true
					}
					if authorityErr == nil {
						if recognized, err := authority.InspectDirtyWorkspaceDiscard(ctx, *r); recognized {
							row.Discardable = err == nil
							row.Reason = "dirty result: use weft workspace recovery-discard"
							if err != nil {
								if !setWorkspaceDiscardRefusal(&row, err) {
									row.Reason = err.Error()
								}
							}
							break
						}
						if r.RecoveryDisposition == executor.WorktreeInspectionOnly {
							// Keeps today's guidance only while discard would accept it; a
							// typed refusal replaces the stale recovery-discard advice.
							setWorkspaceDiscardRefusal(&row, authority.InspectWorkspaceDiscard(ctx, *r))
							break
						}
						d, checkErr := authority.InspectWorkspaceRecovery(ctx, *r)
						if d != nil {
							row.Stage = d.Stage
						}
						empty, discardErr := authority.InspectEmptyDiscard(ctx, *r)
						if empty && readErr == nil {
							row.Discardable = true
							row.Reason = "empty failed workspace: use weft workspace recovery-discard"
							break
						}
						if checkErr == nil {
							row.Reclaimable = true
							row.Reason = ""
							// A reclaimable row keeps its empty reason exactly as before; the
							// code alone still tells the operator that discard would refuse it.
							if code, ok := workspaceDiscardRefusalCode(discardErr); ok {
								row.DiscardRefusal = code
							}
						} else {
							row.Reason = checkErr.Error()
							setWorkspaceDiscardRefusal(&row, discardErr)
						}
					}
				}
			}
			if entry.Err != nil {
				row.InventoryStatus = "unresolved"
				row.InventoryIssue = entry.Issue
				if entry.Record == nil {
					row.Reason = "managed workspace inventory is unresolved"
				}
			}
			result.Entries = append(result.Entries, row)
		}
	}
	return json.NewEncoder(cmd.OutOrStdout()).Encode(result)
}

func runWorkspaceRecoveryReclaim(cmd *cobra.Command, args []string, inputs runtimepath.ProcessInputs) (err error) {
	discard, _ := cmd.Flags().GetBool("discard")
	digest, _ := cmd.Flags().GetString("expected-record")
	if !discard || digest == "" {
		return errors.New("--discard and --expected-record are required")
	}
	if err := requireRecoveryOperator(inputs, "discard"); err != nil {
		return err
	}
	source, layout, err := workspaceRecoveryScopeWithInputs(cmd, inputs.Paths)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
	defer cancel()
	finish, err := maintenance.EnterHost(ctx, source)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, finish()) }()
	entries, err := executor.DiscoverManagedWorktrees(ctx, layout.Workspaces(), source)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Record == nil || entry.Record.WorkspaceID != args[0] {
			continue
		}
		if entry.Record.RecoveryDisposition == executor.WorktreeInspectionOnly {
			return fmt.Errorf("workspace recovery refused: %w", workspaceInspectionReason(entry))
		}
		if entry.Record.ExternalEffectHeld() {
			return errors.New("workspace recovery refused: external effect inspection hold")
		}
		if entry.Err != nil {
			return entry.Err
		}
		// Custody survives a missing local cause or an unavailable origin.
		holdScan := scanWorkspaceRecoveryHolds(ctx, source, inputs.Paths)
		if holdScan.RestartRequired != nil {
			return holdScan.RestartRequired
		}
		if holdScan.State != "complete" && holdScan.State != "no_authority" {
			return fmt.Errorf("workspace recovery refused: provider hold scan %s (%s)", holdScan.State, holdScan.Detail)
		}
		fingerprint := workspaceRecoveryFingerprint(entry.Record)
		for _, hold := range holdScan.Rows {
			if hold.matchesRecord(entry.Record, fingerprint) {
				return fmt.Errorf("workspace recovery refused: provider external-effect hold (%s). "+
					"Run weft workspace recovery-list from the original source checkout to inspect held_executions and coordinate resolution with the grant owner before retrying", hold.Reason)
			}
		}
		authority, err := openWorkspaceRecoveryAttachment(ctx, source, layout, inputs.Paths)
		if err != nil {
			return err
		}
		defer func() { _ = authority.Close() }()
		if err := authority.ReclaimWorkspace(ctx, layout.Workspaces(), *entry.Record, digest); err != nil {
			var refusal *adhoclease.WorkspaceDiscardRefusal
			if errors.As(err, &refusal) {
				return workspaceRefusalMessage("recovery", refusal, inputs.Paths.RuntimeDir)
			}
			return fmt.Errorf("workspace recovery refused: %w", err)
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"workspace_id": args[0], "reclaimed": true, "branch": entry.Record.Branch, "branch_retained": true})
	}
	return errors.New("held workspace not found in this source scope")
}

func workspaceRecoveryFingerprint(r *executor.WorktreeRecord) string {
	ref, ok := r.LeaseReference()
	if !ok {
		return ""
	}
	fingerprint, _ := daemonproto.OutsideDecisionLeaseDigest("workspace_recovery", ref)
	return fingerprint
}

func (h workspaceRecoveryHold) matchesRecord(r *executor.WorktreeRecord, fingerprint string) bool {
	if h.RunID != r.RunID || h.TaskID != r.TaskID {
		return false
	}
	if h.LeaseFingerprint == "" {
		return h.RunID != ""
	}
	return h.LeaseFingerprint == fingerprint
}

func recordWorkspaceRecoveryHold(holds []workspaceRecoveryHold, r *executor.WorktreeRecord, origin, issue string, local bool) string {
	fingerprint := workspaceRecoveryFingerprint(r)
	var reason string
	var fingerprintedMatch bool
	for i := range holds {
		hold := &holds[i]
		if !hold.matchesRecord(r, fingerprint) {
			continue
		}
		if hold.LeaseFingerprint == "" {
			if !local {
				continue
			}
			// The same run and task can cover multiple attempts. Mark every
			// matching workspace as held and retain the first discovered ID
			// on the hold without claiming acquisition-level verification.
			if hold.WorkspaceID == "" {
				hold.WorkspaceID = r.WorkspaceID
				hold.InventoryReason = "matched_by_run_and_task"
			}
		} else {
			if fingerprintedMatch || hold.RuntimeLocator != origin || hold.InventoryReason != "record_unavailable" {
				continue
			}
			fingerprintedMatch = true
			hold.WorkspaceID, hold.InventoryReason = r.WorkspaceID, issue
			if issue == "" {
				hold.InventoryStatus = "complete"
			}
		}
		if reason == "" {
			reason = hold.Reason
		}
	}
	return reason
}

func workspaceDiscardRefusalCode(err error) (string, bool) {
	var refusal *adhoclease.WorkspaceDiscardRefusal
	if !errors.As(err, &refusal) {
		return "", false
	}
	return refusal.Code, true
}

func setWorkspaceDiscardRefusal(row *workspaceRecoveryEntry, err error) bool {
	var refusal *adhoclease.WorkspaceDiscardRefusal
	if !errors.As(err, &refusal) {
		return false
	}
	row.DiscardRefusal = refusal.Code
	row.Reason = refusal.Reason
	return true
}

func workspaceInspectionReason(entry executor.ManagedWorktreeEntry) error {
	if entry.Err != nil {
		return fmt.Errorf("inspection-only: %w", entry.Err)
	}
	return adhoclease.ErrInspectionOnlyWorkspace
}
