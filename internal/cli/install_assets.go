package cli

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"

	"wefthq.dev/weft/internal/install"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/plugin/assets"
)

// errorConflictPolicy is the manifest value that hard-fails aggregation
// on install_as collisions. Aliased here so the --accept-namespace
// downgrade has a single source of truth.
const errorConflictPolicy = "error"

// namespaceConflictPolicy is the policy --accept-namespace rewrites the
// "error" value to. Stored as a constant so the rewrite is auditable
// in code review.
const namespaceConflictPolicy = "namespace"

// Glue between the CLI install command and the per-client asset adapters.
//
// The install command builds a single MergedAssets snapshot from the
// active (not-disabled) plugin set and hands it to each adapter via
// AssetCapableInstaller. Each adapter computes its own plan; the CLI
// either prints the plan (--dry-run) or applies it.

type assetDiscoveryOptions struct {
	strict  bool
	observe func(plugin.DiscoveredPlugin)
}

// loadActivePluginBundles admits installable bundles and their readers without
// starting or materializing a plugin. The same selection feeds install and
// install-check.
func loadActivePluginBundles(projectRoot string, options ...assetDiscoveryOptions) ([]assets.PluginBundle, func(plugin, path string) ([]byte, error), error) {
	var opts assetDiscoveryOptions
	if len(options) > 0 {
		opts = options[0]
	}
	discovered, ownership, err := discoverSkillPublication(projectRoot, opts.strict)
	if err != nil {
		return nil, nil, fmt.Errorf("discover plugins: %w", err)
	}

	readers := make(map[string]func(string) ([]byte, error), len(discovered))
	bundles := make([]assets.PluginBundle, 0, len(discovered))
	for _, dp := range discovered {
		if dp.Manifest == nil || dp.Manifest.Bundle == nil {
			continue
		}
		if !plugin.AdmitBundlePublication(dp.Manifest, ownership) {
			continue
		}
		if opts.observe != nil {
			opts.observe(dp)
		}
		readers[dp.Manifest.Name] = dp.ReadFile
		bundles = append(bundles, assets.PluginBundle{
			PluginName: dp.Manifest.Name,
			Bundle:     dp.Manifest.Bundle,
		})
	}

	readSourceFile := func(pluginName, path string) ([]byte, error) {
		fn, ok := readers[pluginName]
		if !ok || fn == nil {
			return nil, fmt.Errorf("no file reader for plugin %q (disabled or not discovered)", pluginName)
		}
		return fn(path)
	}

	return bundles, readSourceFile, nil
}

// Non-strict skill readers can still serve unmarked sources from degraded
// discovery. With no ownership proof, marked bundles remain ineligible.
func discoverSkillPublication(root string, strict bool) ([]plugin.DiscoveredPlugin, map[string]string, error) {
	inventory, ownership, err := plugin.DiscoverPublicationInventory(root, nil)
	if err == nil || strict {
		return inventory, ownership, err
	}
	slog.Warn("plugin publication ownership unavailable during skill discovery", "error", err)
	disabled, err := plugin.ResolveDisabledSet(root, nil)
	if err != nil {
		return nil, nil, err
	}
	inventory, err = plugin.DiscoverAllIncludingDisabledReadOnly(root)
	if err != nil {
		return nil, nil, err
	}
	return plugin.FilterEnabled(root, inventory, disabled), nil, nil
}

// aggregateInstallAssets is the one-call entry point for the install
// CLI: load plugin bundles, run the Phase 4 aggregator, return the
// merged set + the per-plugin reader. Errors are wrapped so the CLI
// caller can surface them with a single fmt.
func aggregateInstallAssets(projectRoot string) (*assets.MergedAssets, func(plugin, path string) ([]byte, error), error) {
	return aggregateInstallAssetsWithOptions(projectRoot, false)
}

// aggregateInstallAssetsWithOptions is the entry point that
// honors the --accept-namespace flag. When acceptNamespace=true we
// deep-copy the active bundles and rewrite each skill's
// ConflictPolicy="error" to "namespace" before invoking the
// aggregator. The on-disk manifests are NOT modified — the rewrite
// applies to this run only. Slash command policies are left alone
// because slash command collisions have no namespace alternative.
//
// Errors are wrapped so the CLI caller can surface them with a single
// fmt.
func aggregateInstallAssetsWithOptions(projectRoot string, acceptNamespace bool) (*assets.MergedAssets, func(plugin, path string) ([]byte, error), error) {
	bundles, reader, err := loadActivePluginBundles(projectRoot)
	if err != nil {
		return nil, nil, err
	}
	if acceptNamespace {
		bundles = downgradeErrorPolicies(bundles)
	}
	merged, err := assets.Aggregate(bundles)
	if err != nil {
		return nil, nil, fmt.Errorf("aggregate plugin assets: %w", err)
	}
	return merged, reader, nil
}

// downgradeErrorPolicies returns a copy of bundles with every
// skill's ConflictPolicy="error" rewritten to "namespace". The input
// slice and its referenced *plugin.Bundle values are NOT mutated; the
// helper is safe to call on bundles loaded from disk.
// The Bundle value and every top-level Bundle slice are cloned, so changing
// slice elements on the returned bundle cannot mutate the source. Nested
// maps/slices inside those element structs and the Metadata pointer remain
// shared by convention.
//
// Slash command policies are NOT touched. The aggregator hard-errors
// on every slash command collision regardless of policy because slash
// commands have no namespace surface; rewriting them would silently
// misrepresent operator intent.
//
// Pre-existing "namespace" / "override" policies and the empty default
// pass through unchanged. Only the literal "error" policy is rewritten.
func downgradeErrorPolicies(in []assets.PluginBundle) []assets.PluginBundle {
	out := make([]assets.PluginBundle, 0, len(in))
	for _, pb := range in {
		if pb.Bundle == nil {
			out = append(out, pb)
			continue
		}
		bundleCopy := cloneBundleTopLevelSlices(pb.Bundle)
		for i := range bundleCopy.Skills {
			if bundleCopy.Skills[i].ConflictPolicy == errorConflictPolicy {
				bundleCopy.Skills[i].ConflictPolicy = namespaceConflictPolicy
			}
		}
		out = append(out, assets.PluginBundle{
			PluginName: pb.PluginName,
			Bundle:     bundleCopy,
		})
	}
	return out
}

func cloneBundleTopLevelSlices(src *plugin.Bundle) *plugin.Bundle {
	if src == nil {
		return nil
	}
	out := *src
	out.Workflows = slices.Clone(src.Workflows)
	out.Gates = slices.Clone(src.Gates)
	out.Executors = slices.Clone(src.Executors)
	out.Docs = slices.Clone(src.Docs)
	out.Skills = slices.Clone(src.Skills)
	out.SlashCommands = slices.Clone(src.SlashCommands)
	out.Tools = slices.Clone(src.Tools)
	out.Entities = slices.Clone(src.Entities)
	return &out
}

// printAssetPlan emits a human-readable diff for --dry-run / install
// summary output. The format is intentionally line-oriented so it's
// greppable and easy to test:
//
//   - <path>     (skill weft-platform/custom-workflow)
//     ~ <path>     (skill weft-platform/custom-workflow, hash differs)
//   - <path>     (slash_command foo/bar — source no longer present)
//     ! <path>     (drift — on-disk content edited by user)
//     ? <path>     (skipped — cursor: slash commands not yet wired)
//
// Returns true when at least one line was emitted. Used by the caller
// to print "no changes" for empty plans.
func printAssetPlan(w io.Writer, plan *install.AssetPlan, dryRun bool) bool {
	emitted := false
	prefix := ""
	if dryRun {
		prefix = "[dry-run] "
	}
	for _, write := range plan.Writes {
		emitted = true
		marker := "+"
		if write.IsUpdate {
			marker = "~"
		}
		_, _ = fmt.Fprintf(w, "%s%s %s (%s %s/%s)\n", prefix, marker, write.Path, write.Entry.AssetType, write.Entry.SourcePlugin, write.Entry.SourceID)
	}
	for _, rem := range plan.Removals {
		emitted = true
		_, _ = fmt.Fprintf(w, "%s- %s (%s %s/%s — %s)\n", prefix, rem.Path, rem.Entry.AssetType, rem.Entry.SourcePlugin, rem.Entry.SourceID, rem.Reason)
	}
	for _, d := range plan.Drift {
		emitted = true
		_, _ = fmt.Fprintf(w, "%s! %s (drift — %s)\n", prefix, d.Path, d.Reason)
	}
	for _, s := range plan.Skipped {
		emitted = true
		_, _ = fmt.Fprintf(w, "%s? skipped %s/%s (%s — %s)\n", prefix, s.SourcePlugin, s.SourceID, s.AssetType, s.Reason)
	}
	return emitted
}

// runAssetSyncForInstaller drives one Installer through the asset
// lifecycle. Used both for install and uninstall (the only difference
// is which Plan method we call). Returns the first error encountered
// but always tries to print the plan first so operators see context.
//
// dryRun=true short-circuits before ApplyAssets.
func runAssetSyncForInstaller(
	w io.Writer,
	ins install.AssetCapableInstaller,
	ctx install.AssetContext,
	readSourceFile func(plugin, path string) ([]byte, error),
	uninstall, dryRun bool,
) error {
	var (
		plan *install.AssetPlan
		err  error
	)
	if uninstall {
		plan, err = ins.PlanUninstall(ctx)
	} else {
		plan, err = ins.PlanAssets(ctx, readSourceFile)
	}
	if err != nil {
		if errors.Is(err, install.ErrAssetsUnsupportedScope) {
			_, _ = fmt.Fprintf(w, "skipped %s assets: scope %q not supported\n", ins.Name(), ctx.Scope)
			return nil
		}
		return fmt.Errorf("%s plan assets: %w", ins.Name(), err)
	}
	emitted := printAssetPlan(w, plan, dryRun)
	if !emitted && plan.IsEmpty() {
		_, _ = fmt.Fprintf(w, "%s assets: no changes\n", ins.Name())
		return nil
	}
	if dryRun {
		return nil
	}
	if err := ins.ApplyAssets(plan); err != nil {
		return fmt.Errorf("%s apply assets: %w", ins.Name(), err)
	}
	plan.CheckStop(w)
	return nil
}
