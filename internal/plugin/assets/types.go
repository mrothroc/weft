// Package assets implements the active-plugin asset aggregation
// pipeline. It walks loaded, non-disabled plugins, reads each
// one's `bundle.skills[]` and `bundle.slash_commands[]`, and produces a
// deterministic merged list with conflict resolution and provenance.
//
// The pipeline is PURE: no file I/O, no globals, no goroutines. Inputs
// in, outputs out. The install layer owns reading source files and writing the
// resolved assets to AI-client install directories.
//
// The caller is responsible for filtering disabled plugins and ordering
// the input slice — the aggregator processes the slice in the order
// given. This contract mirrors the caller-supplied disable list
// (see internal/plugin/process_provider.go::NewBundledProcessProviderExcluding).
package assets

import (
	"wefthq.dev/weft/internal/plugin"
)

// PluginBundle is the input adapter — a (plugin name, bundle pointer)
// tuple. The caller assembles these from PluginManager.AllPlugins() (or
// equivalent), already filtered to active+enabled+not-disabled plugins,
// in the load order semantically meaningful for override resolution.
//
// A nil Bundle is allowed; it contributes nothing.
type PluginBundle struct {
	PluginName string
	Bundle     *plugin.Bundle
}

// MergedSkill is one resolved skill in the merged set. It carries
// enough provenance for the install layer to render the install file (filename,
// source path within the originating plugin) and the provenance header
// (source plugin, source id, requested-vs-final stem).
type MergedSkill struct {
	// SourcePlugin is the plugin that contributed this skill.
	SourcePlugin string
	// SourceID is the skill's plugin-scoped id (BundleSkill.ID).
	SourceID string
	// Path is the relative path within the source plugin's directory.
	// The install layer reads its content; this layer only carries the path through.
	Path string
	// RequestedInstallStem is what the manifest asked for: BundleSkill.InstallAs
	// when set, otherwise BundleSkill.ID. Preserved for the provenance header
	// so operators can see when their requested filename was renamed.
	RequestedInstallStem string
	// InstallFilename is the final stem after namespace conflict
	// resolution. The install layer appends ".md" and writes the content here.
	InstallFilename string

	Title         string
	Description   string
	TargetClients []string // nil = all clients (preserved verbatim)
	// Priority is resolved: if the manifest left it nil, this is
	// plugin.DefaultBundlePriority (50). If the manifest set 0 explicitly,
	// this is 0. The "unset" signal is gone by this layer because the
	// install layer has no use for it.
	Priority int
	Tags     []string

	// OverridesApplied lists the "<plugin>/<id>" entries from
	// BundleSkill.Overrides that successfully dropped a live asset
	// during this aggregation pass. At most one per skill in practice
	// (the entry that matched the colliding install_as).
	OverridesApplied []string
	// OverridesMissing lists the "<plugin>/<id>" entries that did not
	// match a live asset (target absent, or already dropped by an
	// earlier override). These are warnings, not errors.
	OverridesMissing []string
}

// MergedSlashCommand is one resolved slash command in the merged set.
// Slash commands have no namespace/override resolution — collisions are
// always hard errors — so the struct is simpler than MergedSkill.
type MergedSlashCommand struct {
	SourcePlugin string
	SourceID     string
	// Command is the user-visible token (no leading slash); the AI
	// client surfaces it as "/<Command>".
	Command       string
	Path          string
	Title         string
	Description   string
	TargetClients []string
	Priority      int
	Tags          []string
}

// WarningCode is the stable, machine-readable identifier for an
// AggregationWarning. The install layer may switch on these codes to decide
// surfacing severity; new codes may be added in future minor releases
// but existing codes will remain stable.
type WarningCode string

const (
	// WarnNamespaceRename signals that the namespace conflict policy
	// renamed an asset's install filename to "<plugin>-<id>" form.
	// Both the existing and incoming sides of a namespace collision
	// produce one warning each.
	WarnNamespaceRename WarningCode = "namespace_rename"

	// WarnOverrideTargetMissing signals that an override entry did not
	// match any live asset and was not previously dropped — typically
	// a typo or an optional cross-plugin reference whose target plugin
	// wasn't installed.
	WarnOverrideTargetMissing WarningCode = "override_target_missing"

	// WarnOverrideTargetAlreadyDropped signals that the override entry
	// referenced an asset that was previously dropped by an earlier
	// override. The intent ("I would have overridden this too") is
	// satisfied trivially; we record the warning so operators can
	// audit the chain.
	WarnOverrideTargetAlreadyDropped WarningCode = "override_target_already_dropped"

	// WarnOverrideUnappliedNoCollision signals that an override entry
	// matched a live asset that did NOT collide with the declaring
	// asset's install_as. The override has no destructive effect —
	// both assets are kept — but the manifest's expressed intent was
	// not actionable in this configuration.
	WarnOverrideUnappliedNoCollision WarningCode = "override_unapplied_no_collision"
)

// AggregationWarning is a structured, sortable record of a non-fatal
// aggregation event. The Code field is the stable contract; Message is
// for human display.
type AggregationWarning struct {
	// Code identifies the kind of warning (stable contract).
	Code WarningCode
	// SourceRef is "<plugin>/<asset-id>" of the asset producing the
	// warning. Always set.
	SourceRef string
	// TargetRef is "<plugin>/<asset-id>" of the override target the
	// warning concerns, when applicable. Empty for namespace_rename.
	TargetRef string
	// InstallKey is the install stem in play when the warning was
	// produced. Empty for warnings that don't relate to a specific key.
	InstallKey string
	// Message is the human-readable rendering. Format may evolve;
	// scrapers should key off Code instead.
	Message string
}

// MergedAssets is the output of Aggregate. All slices are sorted
// deterministically:
//   - Skills        by (InstallFilename, SourcePlugin, SourceID)
//   - SlashCommands by (Command, SourcePlugin, SourceID)
//   - Warnings      by (Code, TargetRef, SourceRef, InstallKey)
//
// Two calls to Aggregate over inputs with identical content produce
// MergedAssets values that compare equal byte-for-byte (i.e.
// reflect.DeepEqual returns true and json.Marshal outputs are
// identical).
type MergedAssets struct {
	Skills        []MergedSkill
	SlashCommands []MergedSlashCommand
	Warnings      []AggregationWarning
}
