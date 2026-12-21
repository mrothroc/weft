package install

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"wefthq.dev/weft/internal/plugin/assets"
)

// An earlier change introduced managed-asset planning + application.
//
// Each Installer extends the MCP-entry lifecycle with a parallel
// managed-asset lifecycle: PlanAssets (pure) computes the diff between
// the desired set (from the asset-aggregation phase) and the on-disk index;
// ApplyAssets writes/removes the diffed files and persists the new index.
//
// The split mirrors the existing Read/Upsert/Render/Write split for MCP
// entries and lets the CLI's --dry-run flag reuse the same conditional:
// PlanAssets always runs, ApplyAssets is skipped on dry-run.

// AssetWrite is one file the install plan would write. Bytes is the
// fully-rendered, ready-to-disk content (frontmatter + provenance +
// body). Mode is the file mode for atomicWrite.
type AssetWrite struct {
	Path     string
	Bytes    []byte
	Mode     os.FileMode
	Entry    IndexEntry
	IsUpdate bool // true when an existing managed entry is being overwritten
}

// AssetRemoval is one file the install plan would delete. Reason is for
// human-readable dry-run output ("plugin X disabled", "renamed", ...).
type AssetRemoval struct {
	Path   string
	Reason string
	Entry  IndexEntry
}

// AssetDriftSkipped records a managed entry whose on-disk content no
// longer matches the index hash. We refuse to overwrite or delete such
// files — operator must intervene. The entry stays in the index so the
// next run does not silently re-add it.
type AssetDriftSkipped struct {
	Path   string
	Reason string
	Entry  IndexEntry
}

// AssetSkipped records an asset class the adapter does not support
// (cursor slash commands, codex slash commands). Used for dry-run
// output and operator-facing warnings.
type AssetSkipped struct {
	SourcePlugin string
	SourceID     string
	AssetType    AssetType
	Reason       string
}

// AssetPlan is the result of PlanAssets. Adapters return this value;
// the CLI either prints it (dry-run) or hands it back via ApplyAssets.
//
// The plan is self-contained: ApplyAssets needs only the plan and does
// not re-read source files or re-aggregate. This makes the plan a
// natural unit-test boundary — golden files for plans are byte-stable.
type AssetPlan struct {
	stop *stopHook
	// Client identifies the adapter that produced the plan.
	Client string
	// Scope is the user-or-project scope used.
	Scope Scope
	// IndexPath is the absolute path of the managed index for this
	// (client, scope). ApplyAssets writes here after writes/removals.
	IndexPath string
	// Writes are the files to create or overwrite.
	Writes []AssetWrite
	// Removals are the files to delete.
	Removals []AssetRemoval
	// Drift lists managed entries whose on-disk content was edited by
	// the user since weft last wrote them. We do not touch these.
	Drift []AssetDriftSkipped
	// Skipped lists asset classes the adapter does not support
	// (cursor/codex slash commands today).
	Skipped []AssetSkipped
	// NewIndex is the index that ApplyAssets must persist after writes.
	// Drift entries are preserved into NewIndex so they don't silently
	// re-appear on the next install.
	NewIndex *ManagedIndex
}

// IsEmpty returns true when the plan would not change disk state.
// Used by the CLI to print "no changes".
func (p *AssetPlan) IsEmpty() bool {
	return p.stop == nil && len(p.Writes) == 0 && len(p.Removals) == 0
}

// AssetContext bundles the read-only inputs every adapter needs to plan
// its work. Passed by value so adapters cannot mutate the caller's view.
type AssetContext struct {
	Server MCPServer
	// Scope is the user-or-project scope.
	Scope Scope
	// ProjectRoot is the absolute path of the repo root for project
	// scope; ignored by user-scope adapters.
	ProjectRoot string
	// WeftVersion is stamped into the managed index for diagnostics.
	WeftVersion string
	// Merged is the aggregated plugin asset output. Plan callers must filter
	// target_clients themselves (it's a per-asset annotation, not a
	// per-adapter input).
	Merged *assets.MergedAssets
	// Force, when true, instructs the planner to overwrite a managed
	// file whose on-disk hash diverged from the index entry (drift)
	// instead of refusing the write. The prior on-disk hash is logged
	// at INFO so operators retain an audit trail of what was clobbered.
	// When false (the default) strict drift behavior is preserved.
	Force bool
}

// ErrAssetsUnsupportedScope is returned by PlanAssets when an adapter
// has nothing to do for the requested scope (e.g. codex project scope
// without a usable AGENTS.md path). The CLI treats this like
// ErrUnsupportedScope: log + skip, not fail.
var ErrAssetsUnsupportedScope = errors.New("scope not supported for managed assets")

// AssetCapableInstaller is the managed-asset lifecycle capability. Every
// concrete installer in this package implements it (including the asset-only
// clients gemini and opencode, which do NOT implement MCPRegistrationInstaller).
// It embeds only ClientInstaller — NOT the MCP Installer — so an asset-only
// client need not stub the MCP-config methods it cannot honor.
type AssetCapableInstaller interface {
	ClientInstaller
	// PlanAssets computes the diff between the desired set (ctx.Merged)
	// and the on-disk managed index. Pure — no file writes, only reads.
	// On unsupported scope, returns ErrAssetsUnsupportedScope.
	PlanAssets(ctx AssetContext, readSourceFile func(plugin, path string) ([]byte, error)) (*AssetPlan, error)
	// ApplyAssets executes the plan: writes, removals, then the new
	// index. Idempotent — replaying a freshly-Planned plan is a no-op
	// for files whose content hash already matches.
	ApplyAssets(plan *AssetPlan) error
	// PlanUninstall returns the removal-only plan that uninstall must
	// apply: every managed entry → REMOVE (or block-strip, for codex).
	PlanUninstall(ctx AssetContext) (*AssetPlan, error)
	// ManagedIndexPath returns the absolute path of the managed index for
	// the (scope, root) pair. Every adapter already computes this location
	// internally; exposing it lets callers answer "has this client been
	// onboarded?" (HasManagedAssets) without hardcoding a filename — which
	// would silently misjudge the deliberately-asymmetric codex/project
	// index location.
	ManagedIndexPath(ctx AssetContext) (string, error)
}

// ManagedFilePaths returns the paths of the whole files the installer's
// managed index records, plus the index itself when it records any entry.
// Block entries inside a user-owned file (codex AGENTS.md) are excluded: weft
// owns only the block, never the file. The index is included even when every
// entry is such a block, deliberately: it stores this machine's absolute paths
// and install state, so it is machine-local whatever it records.
func ManagedFilePaths(ins AssetCapableInstaller, ctx AssetContext) ([]string, error) {
	path, err := ins.ManagedIndexPath(ctx)
	if err != nil {
		return nil, err
	}
	idx, err := readManagedIndex(path)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, entry := range idx.Entries {
		if entry.AssetType == AssetTypeAgentsMDBlock {
			continue
		}
		paths = append(paths, entry.Path)
	}
	if len(idx.Entries) > 0 {
		paths = append(paths, path)
	}
	return paths, nil
}

// HasManagedAssets reports whether the given client+scope has already been
// onboarded by weft, i.e. a managed index exists on disk AND records at least
// one entry. It is the predicate for post-install auto-sync: auto-sync is a
// REFRESH of existing client state, never an EXPANSION of it, so it must touch
// only clients the user has already configured and stay silent for the rest.
//
// This deliberately does NOT use binary-on-PATH detection (clientLooksInstalled
// in the CLI): a user who has the `cursor` binary but never ran
// `weft install --client cursor` must not have ~/.cursor written to by an
// unrelated `weft plugin install`. Managed-index presence is the only signal
// that the user opted this client in.
//
// A missing index is not an error — readManagedIndex maps ENOENT to an empty
// index — so an unconfigured client returns (false, nil). A configured index
// that has been emptied (all entries pruned) also returns false, which is
// correct: there is nothing left to refresh.
func HasManagedAssets(ins AssetCapableInstaller, ctx AssetContext) (bool, error) {
	path, err := ins.ManagedIndexPath(ctx)
	if err != nil {
		return false, err
	}
	idx, err := readManagedIndex(path)
	if err != nil {
		return false, err
	}
	return len(idx.Entries) > 0, nil
}

// targetClientMatches returns true when an asset's TargetClients slice
// names this adapter (or is nil/empty, meaning "all clients"). The
// validator already rejects an explicit empty `target_clients: []` so
// nil is the only "all" sentinel callers need to handle.
func targetClientMatches(adapterName string, target []string) bool {
	if len(target) == 0 {
		return true
	}
	for _, c := range target {
		if c == adapterName {
			return true
		}
	}
	return false
}

// safeJoinUnder returns filepath.Join(root, rel...) only when the result
// stays under root after Clean. Defends against a hypothetical crafted
// stem with traversal characters; the manifest validator already
// constrains stems to ^[a-z0-9][a-z0-9-]*$ so this is belt-and-braces.
func safeJoinUnder(root string, rel ...string) (string, error) {
	cleanedRoot, err := filepath.Abs(filepath.Clean(root))
	if err != nil {
		return "", fmt.Errorf("resolve root %s: %w", root, err)
	}
	parts := append([]string{cleanedRoot}, rel...)
	joined := filepath.Clean(filepath.Join(parts...))
	if joined != cleanedRoot && !strings.HasPrefix(joined, cleanedRoot+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes root %q", joined, cleanedRoot)
	}
	return joined, nil
}

// readDiskHash computes the on-disk hash of path for drift detection.
// Missing file returns ("", nil) — the caller treats that as "the user
// already removed the file" (not drift; we'll re-create on next apply).
func readDiskHash(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", fmt.Errorf("read %s for drift check: %w", path, err)
	}
	return hashContent(data), nil
}

// classifyDrift examines an existing managed entry against the file on
// disk and the desired hash. Returns (driftSkipped, ok-to-update). If
// the file is missing on disk, drift is not raised — the caller can
// recreate.
//
// When force=true and drift is detected, classifyDrift returns ok=true
// (allowing the caller to overwrite) and emits a slog.Info audit record
// carrying the prior on-disk hash and the index hash. Use this with
// caution: --force is the operator's explicit opt-in to clobber edits.
func classifyDrift(entry IndexEntry, desiredHash string, force bool) (AssetDriftSkipped, bool, error) {
	diskHash, err := readDiskHash(entry.Path)
	if err != nil {
		return AssetDriftSkipped{}, false, err
	}
	if diskHash == "" {
		// File missing — operator deleted it manually; we'll recreate.
		return AssetDriftSkipped{}, true, nil
	}
	if diskHash != entry.ContentHash {
		if force {
			// --force overrides drift refusal. Log the prior on-disk hash
			// at INFO so operators have a machine-parseable audit trail
			// of what was clobbered.
			slog.Info(
				"force overwrite of managed asset; prior on-disk hash differs from index",
				"path", entry.Path,
				"asset_type", string(entry.AssetType),
				"source_plugin", entry.SourcePlugin,
				"source_id", entry.SourceID,
				"prior_disk_hash", diskHash,
				"index_hash", entry.ContentHash,
			)
			return AssetDriftSkipped{}, true, nil
		}
		return AssetDriftSkipped{
			Path:   entry.Path,
			Reason: fmt.Sprintf("on-disk content hash %s differs from index hash %s", diskHash, entry.ContentHash),
			Entry:  entry,
		}, false, nil
	}
	if diskHash == desiredHash {
		// No change needed.
		return AssetDriftSkipped{}, true, nil
	}
	return AssetDriftSkipped{}, true, nil
}
