package mcp

import (
	"context"
	"fmt"
	"log/slog"

	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/worker/roster"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
	"wefthq.dev/weft/internal/workerlabels"
)

// Source values on WorkerInfo. They name WHERE a row came from so callers can
// tell a live local worker PROCESS (SourceLocal), a configured-but-not-running
// executor (SourceConfigured), and a plugin-provided fleet row
// (SourceRemote/SourceCloud) apart without overloading Status or WorkerID.
const (
	// SourceLocal marks a row built from an entry in the local runtime registry
	// (internal/worker/runtimeregistry) — i.e. an actual worker process that was
	// started with `weft worker start`, with an identity-verified liveness state.
	SourceLocal = "local"

	// SourceConfigured marks an executor DECLARED in the project's daemon.yaml
	// (daemon.LoadConfig). It is capacity the daemon could dispatch to, NOT a
	// running process; WorkerID is synthetic ("configured:<name>") and Status is
	// deliberately not a liveness claim.
	SourceConfigured = "configured"

	// SourceRemote marks a plugin-provided remote/self-managed fleet row.
	SourceRemote = "remote"

	// SourceCloud marks a plugin-provided platform-managed (cloud) row.
	SourceCloud = "cloud"

	// StatusConfigured is the Status on a SourceConfigured row: a declared
	// intent, never a liveness claim.
	StatusConfigured = "configured"
)

// LocalWorkerLister exposes this project's LOCAL execution surface as worker
// entries. It reports TWO distinct kinds of row, tagged by Source:
//
//   - SourceLocal: one row per LIVE runtime-registry entry, carrying the REAL
//     worker id and roster.State (alive/dead/unknown), so "is anything draining
//     this queue?" is answerable. Built via roster.Build (identity-verified
//     liveness), never reimplemented here.
//   - SourceConfigured: one row per executor DECLARED in the project's
//     daemon.yaml, in config order. These are capacity the daemon could use, not
//     running processes — never synthetic "idle" workers.
//
// The configured rows are what feed the "Local engines: ..." lane hint; a
// configured executor that has no running process still advertises its engine.
type LocalWorkerLister struct {
	// projectRoot is the project whose .weft/daemon.yaml supplies the configured
	// executors and whose runtime-registry entries are considered local.
	projectRoot string

	// entries is the runtime-registry read seam for live worker processes.
	// Production uses defaultRuntimeRegistryEntries (the same registry
	// `weft worker list` reads); tests inject hermetic entries.
	entries func() ([]runtimeregistry.Entry, error)

	// loadConfig reads the project's daemon config. nil means
	// daemon.LoadConfig(projectRoot). It re-reads at call time (no cache): an
	// operator who edits daemon.yaml sees the change without an MCP restart.
	loadConfig func(projectRoot string) (*daemon.Config, error)
}

// NewLocalWorkerListerWithRoot binds the lister to a project root: configured
// executors are read from that project's daemon.yaml at call time, and live
// worker processes come from the invocation-captured runtime registry (the same
// one `weft worker list` reads).
func NewLocalWorkerListerWithRoot(projectRoot string, inputs runtimepath.Inputs) *LocalWorkerLister {
	l := NewLocalWorkerListerWithSources(projectRoot, nil, nil)
	l.entries = func() ([]runtimeregistry.Entry, error) { return defaultRuntimeRegistryEntries(inputs) }
	return l
}

// NewLocalWorkerListerWithSources creates a lister with injected read seams: the
// runtime-registry entries function (live worker processes) and the config
// loader (configured executors). A nil loader falls back to daemon.LoadConfig.
// Intended for wiring/tests that need a hermetic lister.
func NewLocalWorkerListerWithSources(projectRoot string, entries func() ([]runtimeregistry.Entry, error), loadConfig func(string) (*daemon.Config, error)) *LocalWorkerLister {
	if entries == nil {
		entries = func() ([]runtimeregistry.Entry, error) { return defaultRuntimeRegistryEntries(runtimepath.Inputs{}) }
	}
	if loadConfig == nil {
		loadConfig = daemon.LoadConfig
	}
	return &LocalWorkerLister{projectRoot: projectRoot, entries: entries, loadConfig: loadConfig}
}

// ListedWorkerRow pairs a WorkerInfo with the source-kind tag. handleExecutionList
// splits rows by Source into the response's `workers` and
// `configured_executors` fields; the two kinds are never mixed.
type ListedWorkerRow struct {
	Info   WorkerInfo
	Source string

	// Executor is non-nil only on SourceConfigured rows and carries the daemon
	// config fields verbatim, so the response needs no reverse-engineering from
	// labels or the synthetic WorkerID.
	Executor *ExecutorSummary
}

// ExecutorSummary is one executor declared in the project's daemon.yaml, as
// reported by the worker execution list. It is a CONFIGURATION fact, not a liveness
// report.
type ExecutorSummary struct {
	Name    string `json:"name"`
	Adapter string `json:"adapter"`
	Model   string `json:"model,omitempty"`
}

// ListWorkers returns the full local execution surface: live worker-process
// rows (Source "local") followed by configured-executor rows (Source
// "configured"). It returns an error when the project's daemon.yaml cannot be
// read or parsed — a silent fallback to boot defaults would hide the very drift
// this surface exists to expose. An unreadable runtime registry is likewise an
// error (liveness cannot be evaluated, which is not a pass).
func (l *LocalWorkerLister) ListWorkers(ctx context.Context) ([]WorkerInfo, error) {
	if l == nil {
		return nil, nil
	}
	rows, err := l.ListRows(ctx)
	if err != nil {
		return nil, err
	}
	infos := make([]WorkerInfo, 0, len(rows))
	for _, r := range rows {
		infos = append(infos, r.Info)
	}
	return infos, nil
}

// ListRows returns the local execution surface as source-tagged rows. It is the
// single producer of this classification, so handleExecutionList and the lane
// snapshotter cannot disagree about which rows are live processes and which are
// configured executors.
func (l *LocalWorkerLister) ListRows(ctx context.Context) ([]ListedWorkerRow, error) {
	if l == nil {
		return nil, nil
	}

	live, err := l.liveRows()
	if err != nil {
		return nil, err
	}
	configured, err := l.configuredRows()
	if err != nil {
		return nil, err
	}

	rows := make([]ListedWorkerRow, 0, len(live)+len(configured))
	rows = append(rows, live...)
	rows = append(rows, configured...)
	return rows, nil
}

// liveRows maps each runtime-registry entry to a Source "local" row using the
// shared roster builder, so liveness is IDENTITY-VERIFIED (alive/dead/unknown),
// never assumed. Labels mirror the registration taxonomy
// (workerlabels.SelfHostedLabels) plus the launch mode.
func (l *LocalWorkerLister) liveRows() ([]ListedWorkerRow, error) {
	if l.entries == nil {
		return nil, nil
	}
	entries, err := l.entries()
	if err != nil {
		return nil, fmt.Errorf("list worker runtime entries: %w", err)
	}

	projectRoot := make(map[string]string, len(entries))
	for _, e := range entries {
		if e.ProjectRoot != "" {
			projectRoot[e.WorkerID] = e.ProjectRoot
		}
	}

	rows := roster.Build(entries)
	infos := make([]ListedWorkerRow, 0, len(rows))
	for _, r := range rows {
		// The entry's OWN recorded root, never this lister's: a worker with no
		// recorded root is not thereby bound to this project.
		labels := workerlabels.SelfHostedLabels(projectRoot[r.WorkerID])
		labels[workerlabels.LabelMode] = r.Mode
		infos = append(infos, ListedWorkerRow{
			Info: WorkerInfo{
				WorkerID: r.WorkerID,
				Labels:   labels,
				Status:   r.State,
				Source:   SourceLocal,
			},
			Source: SourceLocal,
		})
	}
	return infos, nil
}

// configuredRows maps the project's daemon.yaml executors to Source "configured"
// rows, in config order. Status is "configured" — a declared intent, not a
// liveness claim — and Engines carries the executor NAME (what a dispatch's
// --executor selects) so the lane snapshot's "Local engines:" hint reflects
// what the daemon can actually dispatch to.
func (l *LocalWorkerLister) configuredRows() ([]ListedWorkerRow, error) {
	if l.projectRoot == "" {
		return nil, nil
	}
	loader := l.loadConfig
	if loader == nil {
		loader = daemon.LoadConfig
	}
	cfg, err := loader(l.projectRoot)
	if err != nil {
		return nil, fmt.Errorf("reading daemon.yaml for configured executors: %w", err)
	}
	if cfg == nil {
		return nil, nil
	}

	rows := make([]ListedWorkerRow, 0, len(cfg.Executors))
	for _, ex := range cfg.Executors {
		name := ex.Name
		if name == "" {
			continue
		}
		labels := map[string]string{worker.ProjectRootLabel: l.projectRoot}
		rows = append(rows, ListedWorkerRow{
			Info: WorkerInfo{
				WorkerID: "configured:" + name,
				Engines:  []string{name},
				Labels:   labels,
				Status:   StatusConfigured,
				Source:   SourceConfigured,
			},
			Source:   SourceConfigured,
			Executor: &ExecutorSummary{Name: name, Adapter: ex.Adapter, Model: ex.Model},
		})
	}
	return rows, nil
}

// CompositeWorkerLister merges multiple worker listers.
type CompositeWorkerLister struct {
	listers []WorkerLister
	strict  bool
}

// NewCompositeWorkerLister creates a worker lister that concatenates results
// from each non-nil worker lister.
func NewCompositeWorkerLister(listers ...WorkerLister) *CompositeWorkerLister {
	filtered := make([]WorkerLister, 0, len(listers))
	for _, lister := range listers {
		if lister != nil {
			filtered = append(filtered, lister)
		}
	}
	return &CompositeWorkerLister{listers: filtered}
}

// NewStrictCompositeWorkerLister refuses a member error even with local rows.
func NewStrictCompositeWorkerLister(listers ...WorkerLister) *CompositeWorkerLister {
	l := NewCompositeWorkerLister(listers...)
	l.strict = true
	return l
}

// ListWorkers returns all workers from the configured listers in order,
// including SourceConfigured rows (which the lane snapshotter needs). Duplicate
// WorkerIDs are removed, preserving the first-seen entry.
func (l *CompositeWorkerLister) ListWorkers(ctx context.Context) ([]WorkerInfo, error) {
	if l == nil {
		return nil, nil
	}
	rows, err := l.ListRows(ctx)
	if err != nil {
		return nil, err
	}
	infos := make([]WorkerInfo, 0, len(rows))
	for _, r := range rows {
		infos = append(infos, r.Info)
	}
	return infos, nil
}

// ListRows merges source-tagged rows from every configured lister. A member that
// implements RowLister contributes its own classification (so the local
// lister's configured-executor rows keep their executor summaries); any other
// member contributes its plain WorkerInfo rows tagged by their own Source. If
// a member requires a daemon restart, it refuses without partial rows in either
// mode. Other errors permit partial results in non-strict mode; strict mode or
// no successful rows returns the first member error.
func (l *CompositeWorkerLister) ListRows(ctx context.Context) ([]ListedWorkerRow, error) {
	if l == nil {
		return nil, nil
	}

	var rows []ListedWorkerRow
	seen := make(map[string]struct{})
	var errs []error
	for _, lister := range l.listers {
		memberRows, err := listMemberRows(ctx, lister)
		if err != nil {
			if plugin.IsDaemonRestartRequired(err) {
				return nil, fmt.Errorf("list workers: %w", err)
			}
			errs = append(errs, err)
			if l.strict {
				slog.Warn("worker lister failed; refusing inventory", "error", err)
			} else {
				slog.Warn("worker lister failed; using partial results", "error", err)
			}
			continue
		}
		for _, row := range memberRows {
			if _, ok := seen[row.Info.WorkerID]; ok {
				continue
			}
			seen[row.Info.WorkerID] = struct{}{}
			rows = append(rows, row)
		}
	}

	if (l.strict || len(rows) == 0) && len(errs) > 0 {
		return nil, fmt.Errorf("list workers: %w", errs[0])
	}
	return rows, nil
}

// listMemberRows reads one listers's rows, using its source classification when
// it provides one and falling back to its plain worker list otherwise.
func listMemberRows(ctx context.Context, lister WorkerLister) ([]ListedWorkerRow, error) {
	if rowLister, ok := lister.(RowLister); ok {
		return rowLister.ListRows(ctx)
	}
	infos, err := lister.ListWorkers(ctx)
	if err != nil {
		return nil, err
	}
	rows := make([]ListedWorkerRow, 0, len(infos))
	for _, info := range infos {
		rows = append(rows, ListedWorkerRow{Info: info, Source: info.Source})
	}
	return rows, nil
}

var _ WorkerLister = (*LocalWorkerLister)(nil)
var _ RowLister = (*LocalWorkerLister)(nil)
var _ WorkerLister = (*CompositeWorkerLister)(nil)
var _ RowLister = (*CompositeWorkerLister)(nil)
