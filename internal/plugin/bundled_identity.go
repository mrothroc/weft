package plugin

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"path"
	"strings"

	"wefthq.dev/weft/internal/plugin/bundled"
)

// BundledIdentity describes the embedded payload without resolving a runtime
// cache, materializing files, discovering plugins, or starting a subprocess.
type BundledIdentity struct {
	ProtocolVersion   int               `json:"protocol_version"`
	Available         bool              `json:"available"`
	Reason            string            `json:"reason,omitempty"`
	Name              string            `json:"name"`
	Version           string            `json:"version"`
	ContentDigest     string            `json:"content_digest,omitempty"`
	BinaryPath        string            `json:"binary_path"`
	BinarySHA256      string            `json:"binary_sha256,omitempty"`
	Checksums         map[string]string `json:"checksums"`
	SourceChecksums   map[string]string `json:"source_checksums"`
	MaxAggregateBytes int64             `json:"max_aggregate_bytes"`
}

// BundledPayloadReference uses the materializer's existing payload selection and
// digest. SourceChecksums additionally binds an offline observer to the physical
// staged inputs that its helper embedded. The placeholder is never an own binary.
func BundledPayloadReference(pluginName string) (BundledIdentity, error) {
	result := BundledIdentity{ProtocolVersion: 1, MaxAggregateBytes: bundled.MaxAggregateBytes,
		Checksums: map[string]string{}, SourceChecksums: map[string]string{}}
	if !namePattern.MatchString(pluginName) {
		return result, fmt.Errorf("invalid bundled plugin name")
	}
	entries, aggregate, err := bundled.Inventory()
	if err != nil {
		return result, err
	}
	if aggregate < 0 || aggregate > bundled.MaxAggregateBytes {
		return result, fmt.Errorf("invalid bundled inventory aggregate")
	}
	inventory := make(map[string]bundled.Entry, len(entries))
	for _, entry := range entries {
		if _, exists := inventory[entry.Path]; exists {
			return result, fmt.Errorf("duplicate bundled inventory path")
		}
		inventory[entry.Path] = entry
	}
	manifestBytes, err := bundled.FS.ReadFile(path.Join(bundledStagedRoot, pluginName, "plugin.yaml"))
	if err != nil {
		return result, err
	}
	manifest, err := ParseManifest(manifestBytes)
	if err != nil {
		return result, err
	}
	result.Name, result.Version = manifest.Name, manifest.Version
	binary, hasBinary, err := bundledRuntimeBinaryFSPath(pluginName, manifest)
	if err != nil {
		return result, err
	}
	result.BinaryPath = binary
	present, _, err := bundledRuntimeBinaryPresent(pluginName, manifest)
	if err != nil {
		return result, err
	}
	files, err := stagedPluginFilePaths(pluginName)
	if err != nil {
		return result, err
	}
	var total int64
	for _, file := range files {
		sha, size, err := bundledFileSHA256(file)
		if err != nil {
			return result, err
		}
		total += size
		if total > bundled.MaxAggregateBytes {
			return result, fmt.Errorf("bundled reference exceeds aggregate cap")
		}
		if !hasBinary || file != binary {
			entry, exists := inventory[file]
			if !exists || entry.SHA256 != sha || entry.SizeBytes != size {
				return result, fmt.Errorf("bundled reference inventory mismatch: %s", file)
			}
		} else {
			result.BinarySHA256 = sha
		}
		result.Checksums[file], result.SourceChecksums[file] = sha, sha
	}
	raw, err := bundled.FS.ReadFile("inventory.json")
	if err != nil {
		return result, err
	}
	sum := sha256.Sum256(raw)
	result.SourceChecksums["inventory.json"] = hex.EncodeToString(sum[:])
	if !hasBinary || !present {
		result.Reason = "runtime-binary-absent"
		return result, nil
	}
	result.ContentDigest, _, err = bundledPayloadDigest(pluginName, manifest, inventory)
	if err != nil {
		return result, err
	}
	result.Available = true
	return result, nil
}

// BundledChecksumDigest validates marker coordinates, then reduces them through
// the exact same framing used by bundledPayloadDigest. It reads no filesystem.
func BundledChecksumDigest(pluginName string, checksums map[string]string) (string, error) {
	if !namePattern.MatchString(pluginName) || len(checksums) == 0 {
		return "", fmt.Errorf("invalid bundled checksum identity")
	}
	pairs := make([]bundledDigestPair, 0, len(checksums))
	for filename, sha := range checksums {
		rel, err := stagedRelativePath(pluginName, filename)
		if err != nil || !fs.ValidPath(filename) || path.Clean(filename) != filename ||
			strings.ContainsAny(filename, "\\\x00") || rel == materializedMarkerName {
			return "", fmt.Errorf("invalid bundled checksum path")
		}
		decoded, err := hex.DecodeString(sha)
		if err != nil || len(decoded) != sha256.Size || sha != strings.ToLower(sha) {
			return "", fmt.Errorf("invalid bundled checksum SHA256")
		}
		pairs = append(pairs, bundledDigestPair{rel: rel, sha256: sha})
	}
	full, _ := reduceBundledChecksums(pairs)
	return full, nil
}
