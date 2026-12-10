package plugins

import (
	"io/fs"
	"strings"

	sdlccontract "wefthq.dev/weft/sdlc-contract"
)

// lifecycleOverlay maps the BuiltinFS-relative path of each canonical SDLC
// lifecycle YAML to its sdlc-contract name. Those YAMLs no longer ship in
// plugins/weft-local/workflows/ — the contract module owns the only copy.
// Embedded plugin discovery references these paths through the manifest at
// plugins/weft-local/plugin.yaml, so ReadBuiltinFile transparently routes
// them to sdlc-contract.
//
// Non-lifecycle, non-shared-doc paths (manifest, simple-pipeline.yaml,
// skills/*, schemas/*, and the local-only docs) continue to come from
// BuiltinFS unchanged.
var lifecycleOverlay = map[string]string{
	"weft-local/workflows/software-engineering.yaml": "software-engineering",
	"weft-local/workflows/design-lifecycle.yaml":     "design-lifecycle",
	"weft-local/workflows/release-lifecycle.yaml":    "release-lifecycle",
	"weft-local/workflows/escalation-lifecycle.yaml": "escalation-lifecycle",
}

// sharedDocDir is the BuiltinFS-relative directory holding weft-local's docs.
const sharedDocDir = "weft-local/docs/"

// buildDocsOverlay maps each shared SDLC doc topic to the BuiltinFS-relative
// path weft-local's manifest declares for it. Keeping it a pure function of the
// topic list means the overlay never has to be hand-maintained: a topic added to
// sdlc-contract flows through with no edit here.
func buildDocsOverlay(names []string) map[string]string {
	overlay := make(map[string]string, len(names))
	for _, name := range names {
		overlay[sharedDocDir+name+".md"] = name
	}
	return overlay
}

// docsOverlay is derived from every shared topic published by sdlc-contract,
// the authoritative source for these docs. ReadBuiltinFile routes each topic
// to the contract, so any stale copy under plugins/weft-local/docs/ is shadowed
// and never served.
var docsOverlay = buildDocsOverlay(sdlccontract.DocNames())

// ReadBuiltinFile is the canonical BuiltinFS reader for embedded plugin
// discovery. It first checks whether the path matches a canonical SDLC
// lifecycle YAML or shared SDLC doc and routes those reads to sdlc-contract;
// everything else falls through to BuiltinFS.ReadFile with original semantics
// (including the fs.ErrNotExist sentinel for missing paths).
//
// Callers should use this instead of BuiltinFS.ReadFile so the overlay is
// honored consistently. The two production call sites are in
// internal/plugin/embedded_builtin.go (manifest read + asset read).
func ReadBuiltinFile(name string) ([]byte, error) {
	// Normalize forward-slash separators — the fs.FS interface contract
	// requires them and BuiltinFS rejects backslashes regardless of OS.
	name = strings.ReplaceAll(name, "\\", "/")
	if lifecycleName, ok := lifecycleOverlay[name]; ok {
		return sdlccontract.Read(lifecycleName)
	}
	if docName, ok := docsOverlay[name]; ok {
		return sdlccontract.ReadDoc(docName)
	}
	return BuiltinFS.ReadFile(name)
}

// Compile-time guard: BuiltinFS continues to satisfy fs.FS so callers that
// hold the fs.FS reference (rather than calling ReadBuiltinFile) don't lose
// the value. The overlay is additive, not a replacement.
var _ fs.FS = BuiltinFS
