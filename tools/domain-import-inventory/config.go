package main

// defaultDirs is the informational DEFAULT scope for this tool: the host dirs
// the purity guards scan (authority: tools/lint-core-purity/host-scan-dirs.txt)
// plus the domain-coupled trees internal/service and internal/cli. It is
// ACCEPTED as a stated default rather than derived (see
// docs/architecture/guard-scope-inventory.md): -dirs overrides it completely and
// this target never exits non-zero, so a stale default cannot read as green
// certification.
var defaultDirs = []string{
	"core",
	"internal/app",
	"internal/daemon",
	"internal/executor",
	"internal/mcp",
	"internal/plugin",
	"internal/process",
	"internal/service",
	"internal/cli",
}

// allowMarker matches the lint-core-purity exemption token so a file
// that has already been exempted in source shows up as exempted in
// the inventory. The reason text is captured verbatim.
const allowMarker = "purity-allow:"

// pluginRoot is the bare plugins package import path; pluginPrefix is
// the slash-terminated form used to match every plugin subtree
// (weft-local, weft-platform, weft-sdlc, future plugins). The two
// forms together mirror the "exact match or prefix + slash" rule used
// for domainPrefixes — a hypothetical `import "wefthq.dev/weft/plugins"`
// would otherwise be silently skipped. The migration target — route
// through the plugin contract instead of importing the
// implementation — is the same for all forms.
const (
	pluginRoot   = "wefthq.dev/weft/plugins"
	pluginPrefix = pluginRoot + "/"
)

// domainPrefixes are the import-path prefixes that put an import into
// the domain_imports bucket. These mirror the prefixes that
// lint-core-purity's forbiddenImportRules treat as domain leaks, with
// the addition of sdlc-contract (which the lint guard handles
// separately as a forbidden-sdlc-contract-import).
var domainPrefixes = []string{
	"wefthq.dev/weft/internal/model",
	"wefthq.dev/weft/internal/service",
	"wefthq.dev/weft/plugins/weft-local/storage",
	"wefthq.dev/weft/internal/review",
	"wefthq.dev/weft/sdlc-contract",
}

// allowCategoriesForBucket maps an inventory bucket to the set of
// lint-core-purity category tokens that exempt imports in that
// bucket. The lint guard's category model is per-prefix; here we
// collapse to two buckets, so a single bucket may be exempted by
// multiple categories (e.g. domain_imports covers both the
// "domain-import" prefixes and the "sdlc-contract-import" prefix).
var allowCategoriesForBucket = map[string][]string{
	"direct_plugin_imports": {"plugin-import"},
	"domain_imports":        {"domain-import", "sdlc-contract-import"},
}
