package app

import (
	"sort"

	"wefthq.dev/weft/internal/plugin"
)

// catalogTool identifies an admitted route without carrying its live handles.
// Keys are local to one decision; attachment belongs to the calling adapter.
type catalogTool struct {
	Key               int
	Name, OwnerPlugin string
	SourceRank        int
	Blocked           bool
}

type catalogDeclaration struct{ Name, SchemaPath string }

type pluginToolCatalogInput struct {
	Name, Path, State, TransportKind string
	SourceRank                       int
	OwnsComponent, TransportPresent  bool
	ProtocolOnlyOwnership            bool
	PreferredComponentDeclarer       bool
	Declarations                     []catalogDeclaration
	Admitted                         []catalogTool
	Rejections                       []bundleToolRejection
}

// catalogRejectionAuthority retains failed preferred declarations after routing
// ownership rollback, without admitting ordinary failed nonowners as providers.
func catalogRejectionAuthority(p pluginToolCatalogInput) bool {
	return p.OwnsComponent || (p.PreferredComponentDeclarer && p.State == string(plugin.StateFailed))
}

type toolCatalogInput struct {
	Plugins  []pluginToolCatalogInput
	Core     []catalogTool
	Disabled map[string]bool
}

type catalogSelection struct {
	Tool    catalogTool
	Blocked *BlockedTool
}

type catalogDiagnosticKind uint8

const (
	catalogFailed catalogDiagnosticKind = iota
	catalogNotBooted
	catalogProtocolOnly
	catalogShadowed
	catalogLastResort
	catalogCollision
	catalogInversion
)

// catalogDiagnostic is log data, never a logger or an effect callback.
type catalogDiagnostic struct {
	Kind                catalogDiagnosticKind
	Plugin, State, Tool string
	DeclaredTools, Rank int
	Plugins             []string
	Rejection           bundleToolRejection
	Winner              catalogTool
}

type toolCatalogResult struct {
	Selected    []catalogSelection
	Candidates  []catalogTool
	Rejections  []bundleToolRejection
	Diagnostics []catalogDiagnostic
}

type catalogHelpDivergence struct {
	Skipped, Winner catalogTool
	Reason          catalogDiagnosticKind
}

// catalogHelpDivergences identifies declarations worth comparing with the live
// schemas. The highest declaration must be unique, as in the help bootstrap.
func catalogHelpDivergences(input toolCatalogInput, result toolCatalogResult) []catalogHelpDivergence {
	skips := make(map[[2]string]catalogDiagnosticKind)
	for _, diagnostic := range result.Diagnostics {
		switch diagnostic.Kind {
		case catalogFailed, catalogNotBooted, catalogProtocolOnly, catalogShadowed:
			skips[[2]string{diagnostic.Plugin, diagnostic.Tool}] = diagnostic.Kind
		}
	}
	if len(skips) == 0 {
		return nil
	}
	winners := make(map[string]catalogTool)
	for _, selection := range result.Selected {
		// The existing precedence-inversion error already explains a refusal.
		if selection.Blocked == nil && !selection.Tool.Blocked {
			winners[selection.Tool.Name] = selection.Tool
		}
	}
	var declarations []catalogTool
	for i, p := range input.Plugins {
		if input.Disabled[p.Name] {
			continue
		}
		for _, d := range p.Declarations {
			if winner, ok := winners[d.Name]; ok && p.SourceRank > winner.SourceRank {
				declarations = append(declarations, catalogTool{Key: i, Name: d.Name, OwnerPlugin: p.Name, SourceRank: p.SourceRank})
			}
		}
	}
	highest, _ := dedupeCatalogTools(declarations)
	var divergences []catalogHelpDivergence
	for _, declaration := range highest {
		reason, skipped := skips[[2]string{declaration.OwnerPlugin, declaration.Name}]
		if !skipped {
			reason, skipped = skips[[2]string{declaration.OwnerPlugin, ""}]
		}
		if !skipped {
			continue
		}
		// Stdio plugins that lost component ownership are deliberately not
		// booted. Explain the ownership decision rather than its consequence.
		if reason == catalogNotBooted && !input.Plugins[declaration.Key].PreferredComponentDeclarer {
			reason = catalogShadowed
		}
		divergences = append(divergences, catalogHelpDivergence{Skipped: declaration, Winner: winners[declaration.Name], Reason: reason})
	}
	return divergences
}

// ToolCatalogDecision applies ownership, rank and rejection policy to values.
// It performs no I/O, transport access, logging or mutation of its inputs.
func ToolCatalogDecision(input toolCatalogInput) toolCatalogResult {
	result := selectCatalogCandidates(input.Plugins)
	selected, diagnostics := finalizeCatalogTools(result.Candidates, result.Rejections, input.Disabled, input.Core)
	result.Selected = selected
	result.Diagnostics = append(result.Diagnostics, diagnostics...)
	return result
}

// catalogPluginEligibility is shared with admission so skipped declarations
// cannot cause schema reads or admission diagnostics.
func catalogPluginEligibility(p pluginToolCatalogInput) (bool, catalogDiagnostic) {
	d := catalogDiagnostic{Plugin: p.Name, State: p.State, DeclaredTools: len(p.Declarations)}
	if p.ProtocolOnlyOwnership {
		d.Kind = catalogProtocolOnly
		return false, d
	}
	if !catalogRejectionAuthority(p) {
		if p.State == string(plugin.StateFailed) {
			d.Kind = catalogFailed
			return false, d
		}
		if p.TransportKind == "stdio" && p.State != string(plugin.StateActive) {
			d.Kind = catalogNotBooted
			return false, d
		}
	}
	return true, d
}

func selectCatalogCandidates(plugins []pluginToolCatalogInput) toolCatalogResult {
	var result toolCatalogResult
	var lastResort []catalogTool
	ownedNames := make(map[string]bool)
	for _, p := range plugins {
		if eligible, diagnostic := catalogPluginEligibility(p); !eligible {
			if diagnostic.DeclaredTools > 0 {
				result.Diagnostics = append(result.Diagnostics, diagnostic)
			}
			continue
		}
		if catalogRejectionAuthority(p) {
			// Retain rejections independently of transport presence and callable
			// ownership: a failed preferred declarer may own no component.
			result.Rejections = append(result.Rejections, p.Rejections...)
		}
		if !p.TransportPresent {
			continue
		}
		if !p.OwnsComponent {
			lastResort = append(lastResort, p.Admitted...)
			continue
		}
		for _, tool := range p.Admitted {
			ownedNames[tool.Name] = true
		}
		result.Candidates = append(result.Candidates, p.Admitted...)
	}
	for _, tool := range lastResort {
		d := catalogDiagnostic{Plugin: tool.OwnerPlugin, Tool: tool.Name, Kind: catalogLastResort}
		if ownedNames[tool.Name] {
			d.Kind = catalogShadowed
		} else {
			result.Candidates = append(result.Candidates, tool)
		}
		result.Diagnostics = append(result.Diagnostics, d)
	}
	return result
}

func finalizeCatalogTools(candidates []catalogTool, rejections []bundleToolRejection, disabled map[string]bool, core []catalogTool) ([]catalogSelection, []catalogDiagnostic) {
	filtered := make([]catalogTool, 0, len(candidates)+len(core))
	for _, tool := range candidates {
		if !disabled[tool.OwnerPlugin] {
			filtered = append(filtered, tool)
		}
	}
	filtered = append(filtered, core...)
	var admittedRejections []bundleToolRejection
	for _, rejection := range rejections {
		if !disabled[rejection.PluginName] {
			admittedRejections = append(admittedRejections, rejection)
		}
	}
	winners, diagnostics := dedupeCatalogTools(filtered)
	inversions := catalogPrecedenceInversions(winners, admittedRejections)
	var selected []catalogSelection
	if winners != nil {
		selected = make([]catalogSelection, 0, len(winners))
	}
	for _, winner := range winners {
		selection := catalogSelection{Tool: winner}
		if r, ok := inversions[winner.Name]; ok {
			selection.Blocked = &BlockedTool{Tool: winner.Name, RejectedPlugin: r.PluginName, RejectedPluginPath: r.PluginPath, RejectedRank: r.SourceRank, ServingPlugin: winner.OwnerPlugin, ServingRank: winner.SourceRank, SchemaPath: r.SchemaPath, Reason: r.Reason, Kind: r.Kind}
		}
		selected = append(selected, selection)
	}
	// The record builder also serves the legacy direct diagnostic adapter.
	blockedWinners := make([]catalogTool, 0, len(selected))
	for _, selection := range selected {
		winner := selection.Tool
		winner.Blocked = winner.Blocked || selection.Blocked != nil
		blockedWinners = append(blockedWinners, winner)
	}
	return selected, append(diagnostics, catalogInversionDiagnostics(blockedWinners, inversions)...)
}

func dedupeCatalogTools(tools []catalogTool) ([]catalogTool, []catalogDiagnostic) {
	if len(tools) == 0 {
		return nil, nil
	}
	var order []string
	groups := make(map[string][]catalogTool)
	for _, tool := range tools {
		if _, ok := groups[tool.Name]; !ok {
			order = append(order, tool.Name)
		}
		groups[tool.Name] = append(groups[tool.Name], tool)
	}
	out := make([]catalogTool, 0, len(order))
	var diagnostics []catalogDiagnostic
	for _, name := range order {
		group := groups[name]
		winner, rank, conflict := pickCatalogRankWinner(group)
		if conflict {
			plugins := make([]string, 0, len(group))
			for _, tool := range group {
				plugins = append(plugins, tool.OwnerPlugin)
			}
			sort.Strings(plugins)
			diagnostics = append(diagnostics, catalogDiagnostic{Kind: catalogCollision, Tool: name, Rank: rank, Plugins: plugins})
			continue
		}
		out = append(out, winner)
	}
	return out, diagnostics
}

func pickCatalogRankWinner(group []catalogTool) (catalogTool, int, bool) {
	if len(group) == 1 {
		return group[0], group[0].SourceRank, false
	}
	bestRank, winnerIdx, tied := -1, -1, false
	for i, tool := range group {
		switch {
		case tool.SourceRank > bestRank:
			bestRank, winnerIdx, tied = tool.SourceRank, i, false
		case tool.SourceRank == bestRank:
			tied = true
		}
	}
	if winnerIdx < 0 || tied {
		return catalogTool{}, bestRank, true
	}
	return group[winnerIdx], bestRank, false
}

func catalogPrecedenceInversions(selected []catalogTool, rejections []bundleToolRejection) map[string]bundleToolRejection {
	if len(selected) == 0 || len(rejections) == 0 {
		return nil
	}
	winners := make(map[string]catalogTool, len(selected))
	for _, tool := range selected {
		winners[tool.Name] = tool
	}
	var inversions map[string]bundleToolRejection
	for _, rejection := range rejections {
		winner, ok := winners[rejection.Name]
		if !ok || rejection.SourceRank <= winner.SourceRank {
			continue
		}
		current, exists := inversions[rejection.Name]
		if !exists || rejection.SourceRank > current.SourceRank || (rejection.SourceRank == current.SourceRank && rejection.PluginName < current.PluginName) {
			if inversions == nil {
				inversions = make(map[string]bundleToolRejection)
			}
			inversions[rejection.Name] = rejection
		}
	}
	return inversions
}

func catalogInversionDiagnostics(selected []catalogTool, inversions map[string]bundleToolRejection) []catalogDiagnostic {
	winners := make(map[string]catalogTool, len(selected))
	for _, tool := range selected {
		winners[tool.Name] = tool
	}
	names := make([]string, 0, len(inversions))
	for name := range inversions {
		names = append(names, name)
	}
	sort.Strings(names)
	var out []catalogDiagnostic
	for _, name := range names {
		out = append(out, catalogDiagnostic{Kind: catalogInversion, Tool: name, Rejection: inversions[name], Winner: winners[name]})
	}
	return out
}
