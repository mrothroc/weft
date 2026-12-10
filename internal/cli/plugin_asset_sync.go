package cli

import (
	"fmt"

	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/install"
)

// runPostChangeAssetSync runs the post-install/-remove asset refresh and
// converts any failure into an installed-but-unsynced NOTICE rather than a
// command error.
//
// This is deliberate: the plugin-set change already succeeded atomically on
// disk before this runs, so a cosmetic asset problem in a third-party plugin
// (e.g. a declared bundle.skills[].path that was never staged, which fails at
// render with a bare ENOENT) must NOT fail the command or roll the change back.
// Silence is equally unacceptable — the AC requires the user be told — so the
// failure and the concrete retry command are printed. The plugin change stands.
func runPostChangeAssetSync() {
	if err := syncAssetsForConfiguredClients(); err != nil {
		_, _ = fmt.Fprintf(installOutput, "warning: plugin change succeeded but client asset sync failed: %v\n", err)
		_, _ = fmt.Fprintln(installOutput, "the plugin is installed; run 'weft install' to retry syncing client assets")
	}
}

// syncAssetsForConfiguredClients re-runs the managed-asset sync for every AI
// client the user has ALREADY onboarded, after a plugin-set change (weft plugin
// install / remove).
//
// The governing invariant is REFRESH, NEVER EXPAND: auto-sync touches only
// clients with an existing managed index and stays completely silent for the
// rest — no file created, no index created, no output line. Writing into
// ~/.claude or ~/.codex for a client the user deliberately never configured
// would be a worse surprise than the stale-asset bug this fixes, so the
// predicate is managed-index presence (install.HasManagedAssets), NOT
// binary-on-PATH detection.
//
// It reuses the exact machinery `weft install` uses (aggregateInstallAssets +
// syncManagedAssets) rather than forking a second sync implementation. Because
// the desired set is recomputed from the currently-active plugin set on every
// call, prune-on-remove falls out for free: once a removed plugin's dir is
// gone, re-aggregation drops it from the desired set and the existing removal
// path deletes its now-orphaned assets.
//
// force is never passed. A hand-edited managed asset is reported as drift and
// preserved byte-for-byte (see internal/install.classifyDrift); the sync still
// succeeds for everything else.
//
// Output goes through installOutput (the same writer `weft install` uses) so
// the per-client change report is captured by the install test harness and is
// byte-stable/greppable via printAssetPlan.
//
// Errors are returned, not swallowed, so the caller can report
// installed-but-unsynced. The caller MUST NOT treat a returned error as an
// install failure: the plugin is already atomically on disk, and rolling it
// back because a third-party plugin has a cosmetic asset problem would break
// installation for an unrelated reason.
func syncAssetsForConfiguredClients() error {
	root := projectRoot()

	// Auto-sync reads through the same shared resolver as `weft config get`.
	// That keeps the displayed and obeyed values identical and ensures a
	// user-tier opt-out remains effective inside a project unless the project
	// explicitly overrides it.
	resolved, err := config.Resolve(root)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	if resolved.AutoSyncDisabled {
		// Opt-out via config. No mutation, so silence is correct here —
		// the user explicitly asked for no auto-sync.
		return nil
	}

	merged, readSourceFile, err := aggregateInstallAssets(root)
	if err != nil {
		return fmt.Errorf("aggregate plugin assets: %w", err)
	}

	var firstErr error
	for _, ins := range install.AssetInstallers() {
		// User and project client-config scopes are independent: a user who
		// onboarded only project scope in repo A must not get ~/.claude
		// touched, and vice versa. Check each scope on its own.
		for _, scope := range []install.Scope{install.ScopeUser, install.ScopeProject} {
			ctx := install.AssetContext{Scope: scope, ProjectRoot: root}
			configured, err := install.HasManagedAssets(ins, ctx)
			if err != nil {
				if firstErr == nil {
					firstErr = fmt.Errorf("%s (%s): check managed assets: %w", ins.Name(), scope, err)
				}
				continue
			}
			if !configured {
				// Refresh-not-expand: leave unconfigured clients completely
				// untouched, no output. This silence IS the invariant.
				continue
			}
			_, _ = fmt.Fprintf(installOutput, "syncing %s assets (%s):\n", ins.Name(), scope)
			// force=false always: never defeat the drift guard from an
			// unattended side effect of a different command.
			if syncErr := syncManagedAssets(ins, scope, root, merged, readSourceFile, false, false, false); syncErr != nil {
				if firstErr == nil {
					firstErr = syncErr
				}
			}
		}
	}
	return firstErr
}
