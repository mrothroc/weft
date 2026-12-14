package pluginserver

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"wefthq.dev/weft/core/executor"
	coreworker "wefthq.dev/weft/core/worker"
	daemonesc "wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

const worktreePruneBudget = 10 * time.Second

var errWorktreeInspectionPending = errors.New("inspection escalation is unresolved")

type worktreePruneRemover func(context.Context, string, executor.WorktreeRecord, ...*executor.WorkspaceResultRef) error

type worktreePruneSchedule struct {
	ctx    context.Context
	cancel context.CancelFunc
}

type retainedWorktree struct {
	Task          *string  `json:"task"`
	LeaseID       *string  `json:"lease_id"`
	Generation    *string  `json:"generation"`
	Reason        string   `json:"reason"`
	RootPath      string   `json:"root_path"`
	AgeSeconds    *float64 `json:"age_seconds"`
	ManualCommand string   `json:"manual_command"`
	Why           string   `json:"why"`
}

// worktreePruneReportVersion 2 replaced the retained entry's lease token with
// its public fingerprint (lease_id).
const worktreePruneReportVersion = 2

type worktreePruneReport struct {
	Version          int                `json:"version"`
	Source           string             `json:"source"`
	ScannedAt        time.Time          `json:"scanned_at"`
	IncompleteReason string             `json:"incomplete_reason,omitempty"`
	Complete         bool               `json:"complete"`
	Retained         []retainedWorktree `json:"retained"`
}

func shellQuoteWorktree(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}
func retainedEntry(entry executor.ManagedWorktreeEntry, source, reason string, now time.Time) retainedWorktree {
	r := retainedWorktree{Reason: reason, RootPath: entry.RootDir, ManualCommand: "git -C " + shellQuoteWorktree(source) + " worktree remove --force -- " + shellQuoteWorktree(entry.RootDir), Why: "no positive proof recovery is finished"}
	if entry.Record != nil {
		record := entry.Record
		r.Task = &record.TaskID
		// The record's lease token is the weft-local queue row id, a bearer:
		// the report and log carry only its public fingerprint.
		if record.LeaseToken != "" {
			leaseID := coreworker.LeaseID(executor.LeaseRef{Token: record.LeaseToken, Generation: record.LeaseGeneration})
			r.LeaseID = &leaseID
		}
		r.Generation = &record.LeaseGeneration
		if !record.CreatedAt.IsZero() && !record.CreatedAt.After(now) {
			age := now.Sub(record.CreatedAt).Seconds()
			r.AgeSeconds = &age
		}
	}
	return r
}

func (b *daemonWorkerBackend) startPeriodicWorktreePrune(ctx context.Context, fixed *workerBinding) {
	work, _ := ctx.Value(sessionWorkKey{}).(*sessionWork)
	if work == nil || fixed.acquisitionRoot == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.binding != fixed || !b.registered || (b.pruneTicker != nil && b.pruneTicker.ctx.Err() == nil) {
		return
	}
	tickerCtx, cancel := context.WithCancel(work.ctx)
	schedule := &worktreePruneSchedule{ctx: tickerCtx, cancel: cancel}
	if work.start(func() { b.runPeriodicWorktreePrune(schedule, fixed) }) {
		b.pruneTicker = schedule
	} else {
		cancel()
	}
}

// Caller holds b.mu. The serving session joins any outstanding removal.
func (b *daemonWorkerBackend) stopPeriodicWorktreePruneLocked() {
	if b.pruneTicker != nil {
		b.pruneTicker.cancel()
		b.pruneTicker = nil
	}
}

func (b *daemonWorkerBackend) runPeriodicWorktreePrune(schedule *worktreePruneSchedule, fixed *workerBinding) {
	ctx := schedule.ctx
	if ctx.Err() != nil {
		return
	}
	ticks, stop := b.pruneTicks(worktreePruneInterval)
	defer stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
			b.mu.Lock()
			current := b.registered && b.binding == fixed && b.pruneTicker == schedule && ctx.Err() == nil
			b.mu.Unlock()
			if !current {
				return
			}
			if err := b.pruneRegisteredWorkspaces(ctx, fixed.acquisitionRoot, "periodic"); err != nil {
				slog.Warn("worker periodic worktree prune incomplete; deferred to next pass", "error", err)
			}
		}
	}
}

// pruneRegisteredWorkspaces is called only after binding registration. Non-Git
// registrations use no managed worktrees; empty roots are never global scans.
func (b *daemonWorkerBackend) pruneRegisteredWorkspaces(ctx context.Context, root, trigger string) error {
	if !b.prunePass.TryLock() {
		slog.Info("worker worktree prune skipped", "project_root", root, "trigger", trigger, "reason", "pass_in_progress")
		return nil
	}
	defer b.prunePass.Unlock()
	started := time.Now()
	ctx, cancel := b.pruneTimeout(ctx, worktreePruneBudget)
	defer cancel()
	if root == "" {
		err := errors.New("worktree prune requires a registered source root")
		logWorktreePruneSummary(root, trigger, started, worktreePruneStats{}, err)
		return err
	}
	if _, err := executor.WorktreeCommonDirectory(ctx, root); err != nil {
		// Non-Git worker shapes keep their existing ephemeral provisioning.
		logWorktreePruneSummary(root, trigger, started, worktreePruneStats{}, ctx.Err())
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return nil
	}
	layout, err := b.runtimeInputs.Layout()
	if err != nil {
		logWorktreePruneSummary(root, trigger, started, worktreePruneStats{}, err)
		return err
	}
	return pruneWorkerWorkspacesWithLayout(ctx, b.store, root, layout, time.Now().UTC(), trigger, b.pruneRemove)
}

// pruneWorkerWorkspaces preserves the explicit-root test seam. Production uses
// the process-selected layout, including its legacy default behavior.
func pruneWorkerWorkspaces(ctx context.Context, store storage.Store, root, runtimeRoot string, now time.Time) error {
	if root == "" {
		return errors.New("worktree prune requires a registered source root")
	}
	if !filepath.IsAbs(runtimeRoot) {
		return errors.New("worktree prune runtime directory must be outside repository")
	}
	layout, err := runtimepath.Resolve(runtimeRoot, "")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, worktreePruneBudget)
	defer cancel()
	return pruneWorkerWorkspacesWithLayout(ctx, store, root, layout, now, "startup", executor.RemoveManagedWorktreeTree)
}

func pruneWorkerWorkspacesWithLayout(ctx context.Context, store storage.Store, root string, layout runtimepath.Layout, now time.Time, trigger string, removeTree worktreePruneRemover) (retErr error) {
	started := time.Now()
	stats := worktreePruneStats{}
	defer func() { logWorktreePruneSummary(root, trigger, started, stats, retErr) }()
	if root == "" {
		return errors.New("worktree prune requires a registered source root")
	}
	source, err := executor.CanonicalWorktreePath(root)
	if err != nil {
		return err
	}
	common, err := executor.WorktreeCommonDirectory(ctx, source)
	if err != nil {
		return err
	}
	runtimePath, err := executor.CanonicalWorktreePath(layout.Root)
	if err != nil {
		return err
	}
	// Check the original input: canonicalization makes a relative path absolute.
	if !filepath.IsAbs(layout.Root) {
		return errors.New("worktree prune runtime directory must be outside repository")
	}
	if err := executor.ValidateManagedWorktreeLocation(filepath.FromSlash(source), common, filepath.FromSlash(runtimePath)); err != nil {
		return fmt.Errorf("worktree prune runtime directory must be outside repository: %w", err)
	}
	// Prune operates on physical paths while the legacy resolver preserves HOME.
	layout.Root = filepath.FromSlash(runtimePath)
	if err := runtimepath.ValidateLayout(layout); err != nil {
		return err
	}
	base := layout.Workspaces()
	dir := layout.PruneReports()
	canonicalDir, err := executor.CanonicalWorktreePath(dir)
	if err != nil {
		return err
	}
	if canonicalDir != filepath.ToSlash(dir) {
		return errors.New("worktree report directory changed canonical location")
	}
	reportPath := filepath.Join(dir, fmt.Sprintf("%x.json", sha256.Sum256([]byte(source))))
	previous := worktreePruneReport{}
	data, readErr := os.ReadFile(reportPath)
	if readErr == nil {
		if err := json.Unmarshal(data, &previous); err != nil {
			return fmt.Errorf("read retained worktree report: %w", err)
		}
		// Version 1 reports carried the raw lease token; they are still read so
		// an upgraded host rewrites them, and nothing re-emits that field.
		if (previous.Version != 1 && previous.Version != worktreePruneReportVersion) || previous.Source != source {
			return errors.New("retained report identity mismatch")
		}
	} else if !os.IsNotExist(readErr) {
		return readErr
	}
	entries, scanErr := executor.DiscoverManagedWorktrees(ctx, base, source)
	report := worktreePruneReport{Version: worktreePruneReportVersion, Source: source, ScannedAt: now, Complete: scanErr == nil, Retained: []retainedWorktree{}}
	retErr = scanErr
	stats.scanned = len(entries)
	// Open the existing daemon store before taking the SDLC writer reservation.
	// Never create daemon.db merely to look for a missing release certificate.
	_, nativeDecisions := store.(*sqlite.DecisionContextStore)
	var escalations *daemonesc.Store
	escPath := filepath.Join(filepath.FromSlash(source), ".weft", "daemon.db")
	var escErr error
	if !nativeDecisions {
		if _, err := os.Stat(escPath); err == nil {
			escalations, escErr = daemonesc.OpenInbox(ctx, escPath, false)
		} else if !os.IsNotExist(err) {
			escErr = err
		}
	}

	if escalations != nil {
		defer func() { retErr = errors.Join(retErr, escalations.Close()) }()
	}
	deferred := "deferred to next start"
	if trigger == "periodic" {
		deferred = "deferred to next pass"
	}
	for _, entry := range entries {
		reason := "invalid-record"
		removed := false
		var pruneErr error
		if ctx.Err() != nil {
			reason = deferred
			pruneErr = ctx.Err()
		} else if entry.Err != nil {
			reason = "active-unknown"
			pruneErr = entry.Err
			report.Complete = false
		} else if entry.Record != nil {
			record := *entry.Record

			remove := func(removeCtx context.Context) error {
				return removeTree(removeCtx, base, record)
			}
			if nativeDecisions {
				reason, removed, pruneErr = sqlite.PruneWorktreeWithDecisionRecovery(ctx, store, record, root, now, remove)
			} else {
				released := func(checkCtx context.Context) (bool, error) {
					if escErr != nil {
						return false, escErr
					}
					if escalations == nil {
						return false, nil
					}
					rows, err := escalations.ListAllEscalations(checkCtx)
					if err != nil {
						return false, err
					}
					want, err := executor.CanonicalWorktreePath(record.RootDir)
					if err != nil {
						return false, err
					}
					found := false
					for _, row := range rows {
						path := row.WorktreePath
						if path == "" {
							path = row.Metadata["worktree_path"]
						}
						if path == "" {
							if row.TaskID == record.TaskID {
								return false, errors.New("ambiguous escalation path")
							}
							continue
						}
						canonical, err := executor.CanonicalWorktreePath(path)
						if err != nil {
							return false, err
						}
						if canonical != want {
							continue
						}
						if row.TaskID != record.TaskID {
							return false, errors.New("conflicting escalation task")
						}
						found = true
						if row.ResolvedAt == nil {
							return false, errWorktreeInspectionPending
						}
					}
					return found, nil
				}
				reason, removed, pruneErr = sqlite.PruneWorktree(ctx, store, record, root, now, released, remove)
			}
			if removed {
				if err := executor.FinalizeManagedWorktree(ctx, base, record); err != nil {
					reason = "metadata-finalization-failed"
					pruneErr = err
					removed = false
				}
			}
		}
		if removed {
			stats.deleted++
			continue
		}
		if errors.Is(pruneErr, errWorktreeInspectionPending) {
			pruneErr = nil
		}
		if pruneErr != nil {
			retErr = errors.Join(retErr, pruneErr)
			report.Complete = false
		}
		retained := retainedEntry(entry, source, reason, now)
		if pruneErr != nil {
			stats.deferred++
			stats.errors++
			retained.Why = deferred + ": " + pruneErr.Error()
		} else {
			stats.retained++
		}
		report.Retained = append(report.Retained, retained)
		slog.Warn("managed worktree retained", "task", retainedIdentity(retained.Task), "lease_id", retainedIdentity(retained.LeaseID), "generation", retainedIdentity(retained.Generation), "reason", reason, "root_path", entry.RootDir, "error", pruneErr)
	}
	if !report.Complete {
		known := map[string]bool{}
		for _, entry := range report.Retained {
			known[entry.RootPath] = true
		}
		for _, entry := range previous.Retained {
			if !known[entry.RootPath] {
				report.Retained = append(report.Retained, entry)
			}
		}
	}
	if !report.Complete {
		report.IncompleteReason = "prune incomplete: " + fmt.Sprint(retErr)
	}
	if err := writeWorktreePruneReport(reportPath, report); err != nil {
		stats.errors++
		report.Complete = false
		report.IncompleteReason = "prune incomplete: report write: " + err.Error()
		slog.Warn(report.IncompleteReason+"; "+deferred, "source", source, "error", err)
		retErr = errors.Join(retErr, err)
		// A transient write failure may still permit an atomic incomplete report.
		// Permanent failure preserves the previous report and the warning above.
		if retryErr := writeWorktreePruneReport(reportPath, report); retryErr != nil {
			retErr = errors.Join(retErr, retryErr)
		}
	}
	stats.incomplete = !report.Complete
	return retErr
}
func syncWorktreeReportDir(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return f.Sync()
}
func writeWorktreePruneReport(path string, report worktreePruneReport) error {
	if report.Complete && len(report.Retained) == 0 {
		if err := os.Remove(path); err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		return syncWorktreeReportDir(filepath.Dir(path))
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	if canonical != filepath.Clean(dir) {
		return errors.New("report directory changed canonical location")
	}
	stat, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !stat.IsDir() || stat.Mode().Perm() != 0700 {
		return fmt.Errorf("worktree report directory %s has mode %04o; it must be a real directory with mode 0700 (chmod 0700 %s)", dir, stat.Mode().Perm(), dir)
	}
	file, err := os.CreateTemp(dir, ".worktree-prune-*")
	if err != nil {
		return err
	}
	name := file.Name()
	defer func() { _ = file.Close(); _ = os.Remove(name) }() // Best-effort cleanup of this writer's temporary only.
	if err := json.NewEncoder(file).Encode(report); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	return syncWorktreeReportDir(dir)
}

func retainedIdentity(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

type worktreePruneStats struct {
	scanned, deleted, retained, deferred, errors int
	incomplete                                   bool
}

func logWorktreePruneSummary(root, trigger string, started time.Time, stats worktreePruneStats, err error) {
	if err != nil {
		stats.incomplete = true
		if stats.errors == 0 {
			stats.errors = 1
		}
	}
	message := "worker startup worktree prune complete"
	if trigger == "periodic" {
		message = "worker periodic worktree prune complete"
	}
	slog.Info(message, "project_root", root, "scanned", stats.scanned, "deleted", stats.deleted, "retained", stats.retained, "deferred", stats.deferred, "errors", stats.errors, "incomplete", stats.incomplete, "duration", time.Since(started))
}
