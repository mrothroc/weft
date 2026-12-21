package install

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"sort"
)

// managedIndexFilename is the managed-asset index's basename. Every client
// that keeps the index inside its own config directory uses it; codex's
// project scope is the deliberate exception (it lives under <root>/.weft/
// with a client-prefixed name because weft does not own <root>/.codex/).
const managedIndexFilename = ".weft-managed-index.json"

// Managed-asset index.
//
// `<client-config-dir>/.weft-managed-index.json` records every file weft has
// written for a given client+scope. The index is the source of truth for the
// install→re-install delta and for uninstall: weft only ever touches files
// listed here, so user-authored content sitting next to managed files in the
// same directory is never disturbed.
//
// The schema is intentionally tiny and stable. Extensions go in a new
// `schema_version` value; consumers that don't recognize a higher version
// must error rather than silently misinterpret.

// AssetType labels each managed entry so the diff/render code can branch
// on intent (the path alone is not enough — codex's single AGENTS.md path
// can carry an "agents-md-block" entry which is rendered very differently
// from a per-file claude-code skill).
type AssetType string

const (
	// AssetTypeSkill is one weft-managed skill file (claude-code .md, cursor .mdc).
	AssetTypeSkill AssetType = "skill"
	// AssetTypeSlashCommand is one weft-managed slash-command file (claude-code .md).
	AssetTypeSlashCommand AssetType = "slash_command"
	// AssetTypeAgentsMDBlock is the codex marker-block embedded in an
	// AGENTS.md file. The path field points at AGENTS.md; the content_hash
	// is computed over the rendered block bytes only (between sentinels),
	// not the whole file. This lets users edit AGENTS.md outside the block
	// without invalidating the hash.
	AssetTypeAgentsMDBlock AssetType = "agents_md_block"
)

// ManagedIndexSchemaVersion is the on-disk schema version for the index.
// Increment when the IndexEntry shape changes incompatibly.
const ManagedIndexSchemaVersion = 1

// IndexEntry records one weft-managed artifact.
//
// Field order in JSON output is fixed (see writeManagedIndex) so two
// consecutive writes with identical inputs produce byte-identical files.
type IndexEntry struct {
	// Path is the absolute filesystem path of the managed file.
	Path string `json:"path"`
	// AssetType labels the entry kind; see AssetType constants.
	AssetType AssetType `json:"asset_type"`
	// SourcePlugin is the plugin name that contributed the asset.
	SourcePlugin string `json:"source_plugin"`
	// SourceID is the plugin-scoped asset id.
	SourceID string `json:"source_id"`
	// ContentHash is the sha256 of the rendered content as written by
	// weft (`sha256:<64 hex chars>`). For per-file entries this is the
	// hash of the entire file. For agents_md_block entries this is the
	// hash of the rendered block bytes only.
	ContentHash   string `json:"content_hash"`
	StopGroupHash string `json:"stop_group_hash,omitempty"`
}

// ManagedIndex is the parsed `.weft-managed-index.json` document.
type ManagedIndex struct {
	SchemaVersion int          `json:"schema_version"`
	WeftVersion   string       `json:"weft_version"`
	Client        string       `json:"client"`
	Scope         string       `json:"scope"`
	Entries       []IndexEntry `json:"entries"`
}

// readManagedIndex loads the index from path. A missing file yields an
// empty index (not an error) so first-install is indistinguishable from
// "no managed entries". Malformed JSON or an unrecognized future schema
// version is a hard error — silently re-creating the index on parse
// failure would orphan whatever entries it referenced.
func readManagedIndex(path string) (*ManagedIndex, error) {
	idx, _, err := readManagedIndexPresence(path)
	return idx, err
}

// readManagedIndexPresence distinguishes absence without changing first-install semantics.
// Presence and content come from the same read, avoiding an existence-check race.
func readManagedIndexPresence(path string) (*ManagedIndex, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &ManagedIndex{SchemaVersion: ManagedIndexSchemaVersion}, false, nil
		}
		return nil, true, fmt.Errorf("read managed index %s: %w", path, err)
	}
	var idx ManagedIndex
	if err := json.Unmarshal(data, &idx); err != nil {
		return nil, true, fmt.Errorf("parse managed index %s: %w", path, err)
	}
	if idx.SchemaVersion > ManagedIndexSchemaVersion {
		return nil, true, fmt.Errorf(
			"managed index %s has schema_version %d but this weft only understands up to %d; refusing to overwrite",
			path, idx.SchemaVersion, ManagedIndexSchemaVersion,
		)
	}
	if idx.SchemaVersion == 0 {
		// Treat zero as v1 — earlier prototypes may have omitted the field.
		idx.SchemaVersion = ManagedIndexSchemaVersion
	}
	return &idx, true, nil
}

// writeManagedIndex persists idx to path with deterministic byte-output.
// Entries are sorted by (Path, AssetType, SourcePlugin, SourceID) so two
// installs with the same merged set produce identical files. The whole
// document is written atomically (tmp+rename) to match the rest of the
// install package.
func writeManagedIndex(path string, idx *ManagedIndex) error {
	if idx.SchemaVersion == 0 {
		idx.SchemaVersion = ManagedIndexSchemaVersion
	}
	sorted := append([]IndexEntry(nil), idx.Entries...)
	sortIndexEntries(sorted)
	out := ManagedIndex{
		SchemaVersion: idx.SchemaVersion,
		WeftVersion:   idx.WeftVersion,
		Client:        idx.Client,
		Scope:         idx.Scope,
		Entries:       sorted,
	}
	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return fmt.Errorf("encode managed index: %w", err)
	}
	data = append(data, '\n')
	return atomicWrite(path, data, 0o600)
}

// removeManagedIndex deletes the index file. Missing-file is not an error
// — uninstall is idempotent.
func removeManagedIndex(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove managed index %s: %w", path, err)
	}
	return nil
}

// hashContent returns the sha256 of b in `sha256:<hex>` form. The full
// 64-char hex is preserved so the index is unambiguous; truncated forms
// are used only for human-readable provenance comments.
func hashContent(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// sortIndexEntries orders entries by (Path, AssetType, SourcePlugin,
// SourceID). Path is the dominant key because the diff algorithm treats
// each path as a unique slot.
func sortIndexEntries(in []IndexEntry) {
	sort.SliceStable(in, func(i, j int) bool {
		if in[i].Path != in[j].Path {
			return in[i].Path < in[j].Path
		}
		if in[i].AssetType != in[j].AssetType {
			return in[i].AssetType < in[j].AssetType
		}
		if in[i].SourcePlugin != in[j].SourcePlugin {
			return in[i].SourcePlugin < in[j].SourcePlugin
		}
		return in[i].SourceID < in[j].SourceID
	})
}

// indexByPath is a small helper used by every adapter's PlanAssets to
// look up the previous on-disk hash for a candidate path.
func indexByPath(idx *ManagedIndex) map[string]IndexEntry {
	if idx == nil {
		return map[string]IndexEntry{}
	}
	out := make(map[string]IndexEntry, len(idx.Entries))
	for _, e := range idx.Entries {
		out[e.Path] = e
	}
	return out
}
