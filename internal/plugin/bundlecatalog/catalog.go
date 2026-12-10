// Package bundlecatalog is the canonical support catalog for plugin manifest
// bundle sections. Generated authoring documentation consumes this catalog,
// while its completeness test keeps it aligned with plugin.Bundle.
package bundlecatalog

const (
	Active        = "Active"
	InventoryOnly = "Inventory only"
)

// Section describes how the host treats one bundle manifest section.
type Section struct {
	Name     string
	Status   string
	Behavior string
}

// Sections follows the declaration order in plugin.Bundle for stable docs.
var Sections = []Section{
	{Name: "workflows", Status: Active, Behavior: "Loaded into process resolution when `patterns` is enabled."},
	{Name: "gates", Status: Active, Behavior: "Static executable-name inventory for workflow authoring validation; membership does not verify handlers or runtime routing."},
	{Name: "executors", Status: InventoryOnly, Behavior: "Recorded for diagnostics; no executor adapter is registered from this declaration."},
	{Name: "docs", Status: Active, Behavior: "Registered as topics for `weft docs`."},
	{Name: "skills", Status: Active, Behavior: "Merged and installed by `weft install` for supported clients."},
	{Name: "slash_commands", Status: Active, Behavior: "Installed for Claude Code; other clients report an explicit skip."},
	{Name: "tools", Status: Active, Behavior: "Published to CLI/MCP and routed to the declared live component."},
	{Name: "entities", Status: InventoryOnly, Behavior: "Validated and preserved; no storage or CRUD surface is provisioned."},
	{Name: "metadata", Status: Active, Behavior: "Consumed by the host for plugin-contributed vocabulary and capability metadata."},
}
