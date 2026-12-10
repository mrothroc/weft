package plugin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"wefthq.dev/weft/internal/plugin/bundled"
)

const (
	bundledStagedRoot         = "staged"
	bundledContentVersionTTL  = 14 * 24 * time.Hour
	bundledPayloadDigestShort = 16
)

const (
	bundledCacheValidationFull           = "full"
	bundledCacheValidationSampled        = "sampled"
	bundledCacheValidationSize           = "size"
	bundledCacheValidationSampleFraction = 4
)

var bundledExtractBeforeReplaceHook func(versionDir string)

type bundledSHAResult struct {
	sha  string
	size int64
	err  error
}

var bundledFileSHACache sync.Map // map[string]bundledSHAResult

var (
	fileSHA256CallCount   atomic.Int64
	fileSHA256CountActive atomic.Bool
)

type bundledStagedPlugin struct {
	dirName  string
	manifest *Manifest
}

func MaterializeBundled(logger *slog.Logger) ([]DiscoveredPlugin, error) {
	return materializeBundled(logger, nil, true)
}

// materializeBundled reports the bundled tier in discovery precedence order.
// When materialize is false it still attributes each staged plugin to
// SourceBundled with the version directory its cache entry would have, but
// reads the served bytes from the embedded staged tree and never writes the
// cache. Read-only callers (docs commands, docs-only MCP) therefore keep
// bundled provenance without materializing.
func materializeBundled(logger *slog.Logger, missing map[string]*Manifest, materialize bool) ([]DiscoveredPlugin, error) {
	if logger == nil {
		logger = slog.Default()
	}

	entries, aggregateSize, err := bundled.Inventory()
	if err != nil {
		return nil, err
	}
	if aggregateSize > bundled.MaxAggregateBytes {
		return nil, fmt.Errorf("bundled plugin inventory aggregate size %d exceeds maximum %d", aggregateSize, bundled.MaxAggregateBytes)
	}
	invByPath := make(map[string]bundled.Entry, len(entries))
	for _, entry := range entries {
		invByPath[entry.Path] = entry
	}

	staged, err := stagedBundledInventory(logger)
	if err != nil {
		return nil, err
	}

	keepNames := make(map[string]bool, len(staged))
	for _, plugin := range staged {
		keepNames[plugin.manifest.Name] = true
	}
	root, _, err := bundledCacheRoot()
	if err != nil {
		return nil, err
	}
	if err := validateBundledRuntimeCache(root); err != nil {
		return nil, err
	}

	wrote := false
	out := make([]DiscoveredPlugin, 0, len(staged))
	for _, plugin := range staged {
		present, binaryPath, err := bundledRuntimeBinaryPresent(plugin.dirName, plugin.manifest)
		if err != nil {
			return nil, err
		}
		if !present {
			if missing != nil {
				missing[plugin.manifest.Name] = plugin.manifest
			}
			logger.Warn("bundled plugin has only a placeholder binary; run 'make build' to produce the real binary - skipping",
				slog.String("plugin", plugin.manifest.Name),
				slog.String("path", binaryPath),
			)
			continue
		}
		if !materialize {
			_, shortDigest, err := bundledPayloadDigest(plugin.dirName, plugin.manifest, invByPath)
			if err != nil {
				return nil, err
			}
			versionDir := pluginContentVersionDir(root, plugin.manifest.Name, plugin.manifest.Version, shortDigest)
			dirName := plugin.dirName
			out = append(out, DiscoveredPlugin{
				Manifest: plugin.manifest,
				Dir:      versionDir,
				Source:   SourceBundled,
				ReadFile: func(rel string) ([]byte, error) {
					return bundled.FS.ReadFile(path.Join(bundledStagedRoot, dirName, rel))
				},
			})
			continue
		}
		discovered, changed, err := materializeOneWithOutcome(logger, plugin.dirName, plugin.manifest, invByPath)
		if err != nil {
			return nil, err
		}
		wrote = wrote || changed
		out = append(out, discovered)
	}
	if wrote {
		if err := pruneRemovedPluginCaches(logger, root, keepNames); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// dedupeStagedByName returns staged plugins with at most one entry per
// manifest.Name, keeping the first occurrence. Callers must pass a slice already
// ordered so the keeper sorts first for its name (MaterializeBundled sorts by
// (Name, dirName) before calling), which makes the survivor the lowest dirName —
// the same entry the boot loader selects. Shadowed siblings are logged and
// dropped to avoid redundant materialization.
func dedupeStagedByName(logger *slog.Logger, staged []bundledStagedPlugin) []bundledStagedPlugin {
	if logger == nil {
		logger = slog.Default()
	}
	seenName := make(map[string]bool, len(staged))
	deduped := staged[:0]
	for _, plugin := range staged {
		if plugin.manifest == nil {
			continue
		}
		if seenName[plugin.manifest.Name] {
			logger.Warn("skipping bundled plugin shadowed by an earlier staged plugin of the same name",
				slog.String("plugin", plugin.manifest.Name),
				slog.String("shadowed_dir", plugin.dirName),
			)
			continue
		}
		seenName[plugin.manifest.Name] = true
		deduped = append(deduped, plugin)
	}
	return deduped
}

func materializeOne(logger *slog.Logger, pluginName string, manifest *Manifest, invByPath map[string]bundled.Entry) (DiscoveredPlugin, error) {
	discovered, _, err := materializeOneWithOutcome(logger, pluginName, manifest, invByPath)
	return discovered, err
}

func materializeOneWithOutcome(logger *slog.Logger, pluginName string, manifest *Manifest, invByPath map[string]bundled.Entry) (DiscoveredPlugin, bool, error) {
	if logger == nil {
		logger = slog.Default()
	}
	if manifest == nil {
		return DiscoveredPlugin{}, false, fmt.Errorf("bundled plugin manifest is nil")
	}

	root, overridden, err := bundledCacheRoot()
	if err != nil {
		return DiscoveredPlugin{}, false, err
	}
	if err := validateBundledRuntimeCache(root); err != nil {
		return DiscoveredPlugin{}, false, err
	}
	if overridden {
		defaultRoot, err := bundledDefaultCacheRoot()
		if err != nil {
			return DiscoveredPlugin{}, false, err
		}
		logBundledEvent(logger, "cache-override",
			slog.String("default_root", defaultRoot),
			slog.String("override_root", root),
		)
	}

	contentDigest, shortDigest, err := bundledPayloadDigest(pluginName, manifest, invByPath)
	if err != nil {
		return DiscoveredPlugin{}, false, err
	}

	nameDir := pluginNameDir(root, manifest.Name)
	versionDir := pluginContentVersionDir(root, manifest.Name, manifest.Version, shortDigest)
	discovered := bundledDiscoveredPlugin(manifest, versionDir)
	cacheHit := func() (DiscoveredPlugin, bool, error) {
		logBundledEvent(logger, "cache-hit", slog.String("plugin", manifest.Name), slog.String("version", manifest.Version))
		return discovered, false, nil
	}
	if valid, err := verifiedBundledCache(pluginName, manifest, versionDir, invByPath, contentDigest); err != nil {
		return DiscoveredPlugin{}, false, err
	} else if valid {
		return cacheHit()
	}
	if err := prepareBundledRuntimeCache(root); err != nil {
		return DiscoveredPlugin{}, false, err
	}
	lock, err := acquireBundledLock(bundledLockPath(root, manifest.Name))
	if err != nil {
		return DiscoveredPlugin{}, false, err
	}
	defer func() {
		if err := releaseBundledLock(lock); err != nil {
			logger.Debug("failed to release bundled plugin lock", "plugin", manifest.Name, "error", err)
		}
	}()

	if valid, err := verifiedBundledCache(pluginName, manifest, versionDir, invByPath, contentDigest); err != nil {
		return DiscoveredPlugin{}, false, err
	} else if valid {
		return cacheHit()
	}

	start := time.Now()
	if err := extractPlugin(logger, pluginName, manifest, nameDir, versionDir, invByPath, contentDigest, start); err != nil {
		return DiscoveredPlugin{}, false, err
	}
	logBundledEvent(logger, "cache-miss",
		slog.String("plugin", manifest.Name),
		slog.String("version", manifest.Version),
		slog.Int64("duration_ms", time.Since(start).Milliseconds()),
	)
	evictExpiredVersions(logger, nameDir, filepath.Base(versionDir), bundledContentVersionTTL)
	return discovered, true, nil
}

// verifiedBundledCache performs the same integrity checks on both the optimistic
// and locked paths. Replacements observed during verification are cache misses.
func verifiedBundledCache(pluginName string, manifest *Manifest, versionDir string, invByPath map[string]bundled.Entry, contentDigest string) (bool, error) {
	entryBefore, err := os.Stat(versionDir)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	markerPath := filepath.Join(versionDir, materializedMarkerName)
	markerBefore, err := os.Stat(markerPath)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	marker, data, err := readMarkerSnapshot(versionDir)
	if err != nil {
		return false, err
	}
	valid, _, err := materializedCacheValid(pluginName, manifest, versionDir, marker, invByPath, contentDigest)
	if err != nil || !valid {
		return false, err
	}
	_, after, err := readMarkerSnapshot(versionDir)
	if err != nil {
		return false, err
	}
	markerAfter, err := os.Stat(markerPath)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	entryAfter, err := os.Stat(versionDir)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	unchanged := func(before, after os.FileInfo) bool {
		return os.SameFile(before, after) && before.Mode() == after.Mode() && before.Size() == after.Size() && before.ModTime().Equal(after.ModTime())
	}
	return bytes.Equal(data, after) && unchanged(markerBefore, markerAfter) && unchanged(entryBefore, entryAfter), nil
}

func bundledDiscoveredPlugin(manifest *Manifest, versionDir string) DiscoveredPlugin {
	return DiscoveredPlugin{
		Manifest: manifest,
		Dir:      versionDir,
		Source:   SourceBundled,
		ReadFile: diskPluginFileReader(versionDir),
	}
}

func materializedCacheValid(pluginName string, manifest *Manifest, versionDir string, marker *materializedMarker, invByPath map[string]bundled.Entry, contentDigest string) (valid bool, markerMismatch bool, err error) {
	if marker == nil {
		return false, false, nil
	}
	if marker.Version != manifest.Version {
		return false, true, nil
	}
	if marker.ContentDigest != contentDigest {
		return false, true, nil
	}
	if marker.Checksums == nil {
		return false, true, nil
	}

	files, err := stagedPluginFilePaths(pluginName)
	if err != nil {
		return false, false, err
	}
	binaryFSPath, hasRuntimeBinary, err := bundledRuntimeBinaryFSPath(pluginName, manifest)
	if err != nil {
		return false, false, err
	}
	type cachedFile struct {
		fsPath string
		disk   string
		size   int64
		sha256 string
	}
	candidates := make([]cachedFile, 0, len(files))
	for _, fsPath := range files {
		expectedSHA := ""
		expectedSize := int64(0)
		if hasRuntimeBinary && fsPath == binaryFSPath {
			var err error
			expectedSHA, expectedSize, err = bundledFileSHA256(fsPath)
			if err != nil {
				return false, false, err
			}
			if marker.Checksums[fsPath] != expectedSHA {
				return false, true, nil
			}
		} else {
			entry, ok := invByPath[fsPath]
			if !ok {
				return false, true, nil
			}
			expectedSHA = entry.SHA256
			expectedSize = entry.SizeBytes
			if marker.Checksums[fsPath] != expectedSHA {
				return false, true, nil
			}
		}
		rel, err := stagedRelativePath(pluginName, fsPath)
		if err != nil {
			return false, false, err
		}
		disk := filepath.Join(versionDir, filepath.FromSlash(rel))
		info, err := os.Stat(disk)
		if err != nil {
			if os.IsNotExist(err) {
				return false, true, nil
			}
			return false, false, err
		}
		if info.IsDir() || info.Size() != expectedSize {
			return false, true, nil
		}
		candidates = append(candidates, cachedFile{fsPath: fsPath, disk: disk, size: expectedSize, sha256: expectedSHA})
	}

	rehashSet := make(map[string]bool, len(candidates))
	// Hybrid validation keeps full-list marker and size checks for every file,
	// always re-hashes the executable, and lets the mode choose how much
	// additional content hashing a warm start pays for. Sampled is the default:
	// a content-digest-keyed slice gives each version a stable integrity pass
	// without returning to full-cache hashing on every boot.
	switch bundledCacheValidationMode() {
	case bundledCacheValidationFull:
		for _, candidate := range candidates {
			rehashSet[candidate.fsPath] = true
		}
	case bundledCacheValidationSize:
		// Lowest boot cost: trust marker metadata plus file size for
		// non-executable files. The runtime binary is still re-hashed below.
	case bundledCacheValidationSampled:
		paths := make([]string, 0, len(candidates))
		for _, candidate := range candidates {
			paths = append(paths, candidate.fsPath)
		}
		rehashSet = selectRehashSample(paths, contentDigest, bundledCacheValidationSampleFraction)
	}
	if hasRuntimeBinary {
		rehashSet[binaryFSPath] = true
	}

	for _, candidate := range candidates {
		if !rehashSet[candidate.fsPath] {
			continue
		}
		actual, err := fileSHA256(candidate.disk)
		if err != nil {
			if os.IsNotExist(err) {
				return false, true, nil
			}
			return false, false, err
		}
		if actual != candidate.sha256 {
			return false, true, nil
		}
	}
	return true, false, nil
}

func bundledCacheValidationMode() string {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("WEFT_BUNDLED_CACHE_VALIDATION"))) {
	case bundledCacheValidationFull:
		return bundledCacheValidationFull
	case bundledCacheValidationSize:
		return bundledCacheValidationSize
	case bundledCacheValidationSampled, "":
		return bundledCacheValidationSampled
	default:
		return bundledCacheValidationSampled
	}
}

func selectRehashSample(sortedRelPaths []string, contentDigest string, fraction int) map[string]bool {
	selected := make(map[string]bool)
	if len(sortedRelPaths) == 0 {
		return selected
	}
	if fraction <= 1 {
		for _, relPath := range sortedRelPaths {
			selected[relPath] = true
		}
		return selected
	}

	seed := bundledRehashSampleSeed(contentDigest)
	// Reduce the seed modulo the (small) divisors in uint64 space, then take the
	// remainder as an int. The result is always in [0, divisor) and divisor fits
	// an int, so the converted value is always representable (no overflow).
	offset := boundedIndex(seed, fraction)
	for i, relPath := range sortedRelPaths {
		if i%fraction == offset {
			selected[relPath] = true
		}
	}
	if len(selected) == 0 {
		selected[sortedRelPaths[boundedIndex(seed, len(sortedRelPaths))]] = true
	}
	return selected
}

// boundedIndex returns seed mod divisor as an int in [0, divisor). divisor must
// be > 0 (callers pass a positive fraction or slice length). The remainder is
// strictly less than divisor, and divisor is an int, so the result always fits
// an int regardless of seed magnitude — making the conversion overflow-safe.
func boundedIndex(seed uint64, divisor int) int {
	if divisor <= 0 {
		return 0
	}
	// Mask the seed to 63 bits before any signed conversion so the result is a
	// non-negative int on every platform (no uint64->int overflow), then reduce
	// modulo the divisor.
	masked := int64(seed & 0x7fffffffffffffff)
	return int(masked % int64(divisor))
}

func bundledRehashSampleSeed(contentDigest string) uint64 {
	digest := strings.TrimSpace(contentDigest)
	prefixLen := len(digest)
	if prefixLen > 16 {
		prefixLen = 16
	}
	if prefixLen%2 != 0 {
		prefixLen--
	}
	if prefixLen > 0 {
		if bytes, err := hex.DecodeString(digest[:prefixLen]); err == nil && len(bytes) > 0 {
			var seed uint64
			for _, b := range bytes {
				seed = (seed << 8) | uint64(b)
			}
			return seed
		}
	}

	sum := sha256.Sum256([]byte(contentDigest))
	var seed uint64
	for _, b := range sum[:8] {
		seed = (seed << 8) | uint64(b)
	}
	return seed
}

func bundledPayloadDigest(pluginName string, manifest *Manifest, invByPath map[string]bundled.Entry) (string, string, error) {
	if manifest == nil {
		return "", "", fmt.Errorf("bundled plugin manifest is nil")
	}

	files, err := stagedPluginFilePaths(pluginName)
	if err != nil {
		return "", "", err
	}
	binaryFSPath, hasRuntimeBinary, err := bundledRuntimeBinaryFSPath(pluginName, manifest)
	if err != nil {
		return "", "", err
	}

	pairs := make([]bundledDigestPair, 0, len(files))
	for _, fsPath := range files {
		rel, err := stagedRelativePath(pluginName, fsPath)
		if err != nil {
			return "", "", err
		}
		sha := ""
		if hasRuntimeBinary && fsPath == binaryFSPath {
			sha, _, err = bundledFileSHA256(fsPath)
			if err != nil {
				return "", "", err
			}
		} else {
			entry, ok := invByPath[fsPath]
			if !ok {
				return "", "", fmt.Errorf("bundled plugin inventory missing %q", fsPath)
			}
			sha = entry.SHA256
		}
		pairs = append(pairs, bundledDigestPair{rel: rel, sha256: sha})
	}
	full, short := reduceBundledChecksums(pairs)
	return full, short, nil
}

type bundledDigestPair struct {
	rel    string
	sha256 string
}

// reduceBundledChecksums is the single payload framing/sorting implementation.
// Both materialization and read-only marker provenance use these exact bytes.
func reduceBundledChecksums(pairs []bundledDigestPair) (string, string) {
	sort.Slice(pairs, func(i, j int) bool {
		return pairs[i].rel < pairs[j].rel
	})

	hasher := sha256.New()
	for _, pair := range pairs {
		_, _ = hasher.Write([]byte(pair.rel))
		_, _ = hasher.Write([]byte{0})
		_, _ = hasher.Write([]byte(pair.sha256))
		_, _ = hasher.Write([]byte{'\n'})
	}
	full := hex.EncodeToString(hasher.Sum(nil))
	return full, full[:bundledPayloadDigestShort]
}

func evictExpiredVersions(logger *slog.Logger, nameDir, keepDirName string, ttl time.Duration) {
	if err := validateBundledRuntimeDestination(nameDir); err != nil {
		slog.Warn("refusing bundled cache eviction", "error", err)
		return
	}
	if logger == nil {
		logger = slog.Default()
	}

	entries, err := os.ReadDir(nameDir)
	if err != nil {
		if os.IsNotExist(err) {
			return
		}
		logger.Warn("failed to read bundled plugin cache directory for eviction",
			slog.String("dir", nameDir),
			slog.Any("error", err),
		)
		return
	}

	now := time.Now()
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		// The lock file is a sibling of nameDir.
		if name == keepDirName || strings.HasPrefix(name, ".tmp-extract-") {
			continue
		}

		dir := filepath.Join(nameDir, name)
		if err := validateBundledRuntimeDestination(dir); err != nil {
			logger.Warn("refusing bundled cache eviction", "error", err)
			return
		}
		info, err := entry.Info()
		if err != nil {
			logger.Warn("failed to stat bundled plugin cache sibling for eviction",
				slog.String("dir", dir),
				slog.Any("error", err),
			)
			continue
		}

		lastUsedAt := info.ModTime()
		marker, err := readMarker(dir)
		if err != nil {
			logger.Warn("failed to read bundled plugin cache marker for eviction; using directory mtime",
				slog.String("dir", dir),
				slog.Any("error", err),
			)
		} else if marker != nil && !marker.LastUsedAt.IsZero() {
			lastUsedAt = marker.LastUsedAt
		}

		if now.Sub(lastUsedAt) <= ttl {
			continue
		}

		if err := os.RemoveAll(dir); err != nil {
			logger.Warn("failed to evict expired bundled plugin cache sibling",
				slog.String("dir", dir),
				slog.Any("error", err),
			)
			continue
		}
		logBundledEvent(logger, "stale-artifact-replacement",
			slog.String("plugin", filepath.Base(nameDir)),
			slog.String("prior_version", name),
			slog.String("new_version", keepDirName),
		)
	}
}

func extractPlugin(logger *slog.Logger, pluginName string, manifest *Manifest, nameDir, versionDir string, invByPath map[string]bundled.Entry, contentDigest string, lastUsedAt time.Time) error {
	for _, path := range []string{nameDir, versionDir} {
		if err := validateBundledRuntimeDestination(path); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(nameDir, 0o755); err != nil {
		return fmt.Errorf("creating bundled plugin cache directory %q: %w", nameDir, err)
	}

	tempDir, err := os.MkdirTemp(nameDir, ".tmp-extract-*")
	if err != nil {
		return fmt.Errorf("creating bundled plugin temp directory: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(tempDir)
		}
	}()
	if err := os.Chmod(tempDir, 0o755); err != nil {
		return fmt.Errorf("setting bundled plugin temp directory mode: %w", err)
	}

	files, err := stagedPluginFilePaths(pluginName)
	if err != nil {
		return err
	}
	binaryFSPath, hasRuntimeBinary, err := bundledRuntimeBinaryFSPath(pluginName, manifest)
	if err != nil {
		return err
	}
	checksums := make(map[string]string, len(files))
	for _, fsPath := range files {
		rel, err := stagedRelativePath(pluginName, fsPath)
		if err != nil {
			return err
		}
		dest := filepath.Join(tempDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return fmt.Errorf("creating bundled plugin file directory %q: %w", filepath.Dir(dest), err)
		}

		src, err := bundled.FS.Open(fsPath)
		if err != nil {
			return fmt.Errorf("opening bundled plugin file %q: %w", fsPath, err)
		}
		mode := os.FileMode(0o644)
		if hasRuntimeBinary && fsPath == binaryFSPath {
			mode = 0o755
		}
		destFile, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
		if err != nil {
			_ = src.Close()
			return fmt.Errorf("creating bundled plugin file %q: %w", dest, err)
		}
		hasher := sha256.New()
		_, copyErr := io.Copy(io.MultiWriter(destFile, hasher), src)
		srcCloseErr := src.Close()
		destCloseErr := destFile.Close()
		if copyErr != nil {
			return fmt.Errorf("copying bundled plugin file %q: %w", fsPath, copyErr)
		}
		if srcCloseErr != nil {
			return fmt.Errorf("closing bundled plugin source file %q: %w", fsPath, srcCloseErr)
		}
		if destCloseErr != nil {
			return fmt.Errorf("closing bundled plugin file %q: %w", dest, destCloseErr)
		}

		actual := hex.EncodeToString(hasher.Sum(nil))
		if hasRuntimeBinary && fsPath == binaryFSPath {
			checksums[fsPath] = actual
			continue
		}
		entry, ok := invByPath[fsPath]
		expected := ""
		if ok {
			expected = entry.SHA256
		}
		if !ok || actual != expected {
			logBundledEvent(logger, "checksum-failure",
				slog.String("path", fsPath),
				slog.String("expected", expected),
				slog.String("actual", actual),
			)
			return fmt.Errorf("bundled plugin checksum mismatch for %q", fsPath)
		}
		checksums[fsPath] = entry.SHA256
	}

	if err := writeMarker(tempDir, &materializedMarker{
		Version:       manifest.Version,
		ContentDigest: contentDigest,
		LastUsedAt:    lastUsedAt,
		Checksums:     checksums,
	}); err != nil {
		return err
	}
	if hook := bundledExtractBeforeReplaceHook; hook != nil {
		hook(versionDir)
	}
	if err := os.RemoveAll(versionDir); err != nil {
		return fmt.Errorf("removing previous bundled plugin version directory %q: %w", versionDir, err)
	}
	if err := os.Rename(tempDir, versionDir); err != nil {
		return fmt.Errorf("committing bundled plugin cache %q: %w", versionDir, err)
	}
	committed = true
	return nil
}

func stagedPluginFilePaths(pluginName string) ([]string, error) {
	root := path.Join(bundledStagedRoot, pluginName)
	var files []string
	if err := fs.WalkDir(bundled.FS, root, func(fsPath string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if _, err := stagedRelativePath(pluginName, fsPath); err != nil {
			return err
		}
		files = append(files, fsPath)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("walking bundled staged plugin %q: %w", pluginName, err)
	}
	sort.Strings(files)
	return files, nil
}

func stagedRelativePath(pluginName, fsPath string) (string, error) {
	prefix := path.Join(bundledStagedRoot, pluginName) + "/"
	if !strings.HasPrefix(fsPath, prefix) {
		return "", fmt.Errorf("bundled staged path %q is outside plugin %q", fsPath, pluginName)
	}
	rel := path.Clean(strings.TrimPrefix(fsPath, prefix))
	if rel == "." || path.IsAbs(rel) || strings.HasPrefix(rel, "../") {
		return "", fmt.Errorf("invalid bundled staged relative path %q", rel)
	}
	return rel, nil
}

func bundledRuntimeBinaryPresent(pluginName string, manifest *Manifest) (bool, string, error) {
	fsPath, ok, err := bundledRuntimeBinaryFSPath(pluginName, manifest)
	if err != nil {
		return false, "", err
	}
	if !ok {
		return true, "", nil
	}
	info, err := fs.Stat(bundled.FS, fsPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, fsPath, nil
		}
		return false, fsPath, fmt.Errorf("stat bundled plugin runtime binary %q: %w", fsPath, err)
	}
	if info.IsDir() {
		return false, fsPath, fmt.Errorf("bundled plugin runtime binary %q is a directory", fsPath)
	}
	return true, fsPath, nil
}

func bundledRuntimeBinaryFSPath(pluginName string, manifest *Manifest) (string, bool, error) {
	if manifest == nil || manifest.Transport != "stdio" || manifest.Binary == "" {
		return "", false, nil
	}
	rel := path.Clean(manifest.Binary)
	if rel == "." || path.IsAbs(rel) || strings.HasPrefix(rel, "../") {
		return "", false, fmt.Errorf("invalid bundled plugin runtime binary path %q", manifest.Binary)
	}
	return path.Join(bundledStagedRoot, pluginName, rel), true, nil
}

func bundledFileSHA256(fsPath string) (string, int64, error) {
	if cached, ok := bundledFileSHACache.Load(fsPath); ok {
		result := cached.(bundledSHAResult)
		return result.sha, result.size, result.err
	}

	file, err := bundled.FS.Open(fsPath)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = file.Close() }()

	hasher := sha256.New()
	size, err := io.Copy(hasher, file)
	if err != nil {
		return "", 0, err
	}
	sha := hex.EncodeToString(hasher.Sum(nil))
	bundledFileSHACache.Store(fsPath, bundledSHAResult{sha: sha, size: size})
	return sha, size, nil
}

func fileSHA256(filename string) (string, error) {
	if fileSHA256CountActive.Load() {
		fileSHA256CallCount.Add(1)
	}
	file, err := os.Open(filename)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()

	return checksumFile(file)
}

func logBundledEvent(logger *slog.Logger, event string, attrs ...slog.Attr) {
	if logger == nil {
		logger = slog.Default()
	}
	eventAttrs := append([]slog.Attr{slog.String("event", event)}, attrs...)
	logger.LogAttrs(context.Background(), slog.LevelInfo, "bundled plugin cache", eventAttrs...)
}

// stagedBundledInventory shares metadata selection without opening the cache.
func stagedBundledInventory(logger *slog.Logger) ([]bundledStagedPlugin, error) {
	pluginDirs, err := fs.ReadDir(bundled.FS, bundledStagedRoot)
	if err != nil {
		return nil, fmt.Errorf("reading bundled staged plugins: %w", err)
	}

	staged := make([]bundledStagedPlugin, 0, len(pluginDirs))
	for _, dir := range pluginDirs {
		if !dir.IsDir() {
			continue
		}
		pluginDir := dir.Name()
		manifestBytes, err := bundled.FS.ReadFile(path.Join(bundledStagedRoot, pluginDir, "plugin.yaml"))
		if err != nil {
			return nil, fmt.Errorf("reading bundled plugin manifest %q: %w", pluginDir, err)
		}
		manifest, err := ParseManifest(manifestBytes)
		if err != nil {
			return nil, fmt.Errorf("parsing bundled plugin manifest %q: %w", pluginDir, err)
		}
		staged = append(staged, bundledStagedPlugin{dirName: pluginDir, manifest: manifest})
	}

	sort.SliceStable(staged, func(i, j int) bool {
		if staged[i].manifest.Name == staged[j].manifest.Name {
			return staged[i].dirName < staged[j].dirName
		}
		return staged[i].manifest.Name < staged[j].manifest.Name
	})

	// Dedupe staged plugins by manifest name before materializing. Two staged
	// directories may declare the same manifest.Name; only the first (lowest
	// dirName after the stable sort above) is the one the boot loader selects,
	// so materializing the shadowed siblings is redundant disk I/O and cache
	// thrash. Skipping them keeps MaterializeBundled's output unique by name and
	// consistent with DiscoverAllIncludingDisabled before DiscoverEnabled filters.
	return dedupeStagedByName(logger, staged), nil

}
