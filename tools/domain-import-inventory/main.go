// Command domain-import-inventory produces a deterministic inventory of
// production Go imports from generic host packages (and the
// internal/service, internal/cli, and internal/mcp domain-coupled trees)
// into domain packages or weft-local plugin packages.
//
// This tool is INFORMATIONAL — it never exits non-zero on the presence
// of an import. The gating job belongs to tools/lint-core-purity and to
// the pending purity tests. The inventory exists so a migration sequence
// can be planned against a snapshot rather than a moving target, and so
// future diffs of the snapshot are reviewable.
//
// Scope:
//
//   - Walks every directory passed via -dirs (default: the union of the
//     paths lint-core-purity scans plus internal/service, internal/cli,
//     and internal/mcp).
//
//   - Parses each *.go file that is NOT a *_test.go file. Tests
//     legitimately import plugin and domain packages for fixtures.
//
//   - Classifies every import whose path starts with one of the
//     watched prefixes into exactly one of two buckets:
//
//     direct_plugin_imports — wefthq.dev/weft/plugins/...
//     (the per-task callout specifically names weft-local plugin
//     packages; this bucket includes any plugin tree because the
//     migration target is the same: route through the plugin
//     contract instead of importing the implementation).
//
//     domain_imports — internal/model, internal/service,
//     internal/storage, internal/review, and the
//     sdlc-contract module. These are the SDLC/domain entity and
//     service surfaces that will move behind plugin-owned adapters.
//
//   - For each import it records the importer's directory (relative to
//     the repo root), the file:line, the imported path, and whether
//     the importing line carries a purity-allow marker (the same
//     allowlist token lint-core-purity uses, so today's exemptions
//     show up as exempted in the inventory). Both forms of marker the
//     lint guard recognises are detected here:
//
//     a) line/doc-comment markers: "purity-allow:<reason>" on the
//     import line or in the doc comment immediately above it.
//
//     b) category-level markers: "purity-allow:<category>:<reason>"
//     anywhere in the file's comments, where <category> matches
//     one of the lint guard's allowCategory tokens
//     (plugin-import, domain-import, sdlc-contract-import,
//     deleted-internal-gate-import). A category marker exempts
//     EVERY matching import in the file.
//
// Output: a single JSON document on stdout with two top-level keys:
// "direct_plugin_imports" and "domain_imports". Each value is a JSON
// array, sorted by (importer_dir, file, line, import_path), so that
// re-running the tool against unchanged sources produces byte-identical
// output and `git diff` over a saved snapshot is reviewable.
//
// Usage:
//
//	go run ./tools/domain-import-inventory                # default dirs
//	go run ./tools/domain-import-inventory -dirs DIR1,DIR2 # custom dirs
//	go run ./tools/domain-import-inventory -summary       # add counts summary
//
// The default directory set deliberately overlaps with
// lint-core-purity's default so the union is well-defined and easy to
// reason about; the inventory additionally walks the three
// domain-coupled trees that the lint guard does NOT scan today.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
)

func main() {
	dirsFlag := flag.String("dirs", strings.Join(defaultDirs, ","), "comma-separated directories to walk relative to the repo root")
	rootFlag := flag.String("root", "", "repository root (default: cwd or the parent of -dirs[0])")
	includeSummary := flag.Bool("summary", false, "include a counts summary block in the JSON output")
	flag.Parse()

	root, err := resolveRoot(*rootFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "domain-import-inventory: resolve root: %v\n", err)
		os.Exit(2)
	}

	dirs := splitNonEmpty(*dirsFlag, ",")
	rep, err := inventory(root, dirs)
	if err != nil {
		fmt.Fprintf(os.Stderr, "domain-import-inventory: %v\n", err)
		os.Exit(2)
	}

	if *includeSummary {
		rep.Summary = buildSummary(rep)
	}

	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(rep); err != nil {
		fmt.Fprintf(os.Stderr, "domain-import-inventory: encode: %v\n", err)
		os.Exit(2)
	}
}
