package plugin

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/internal/plugin/bundled"
	"wefthq.dev/weft/internal/testutil/bundledprereq"
)

type bundledLogRecord struct {
	attrs map[string]any
}

type bundledLogHandler struct {
	mu      sync.Mutex
	records []bundledLogRecord
}

func (h *bundledLogHandler) Enabled(context.Context, slog.Level) bool {
	return true
}

func (h *bundledLogHandler) Handle(_ context.Context, record slog.Record) error {
	attrs := make(map[string]any)
	record.Attrs(func(attr slog.Attr) bool {
		attrs[attr.Key] = slogValue(attr.Value)
		return true
	})

	h.mu.Lock()
	defer h.mu.Unlock()
	h.records = append(h.records, bundledLogRecord{attrs: attrs})
	return nil
}

func (h *bundledLogHandler) WithAttrs([]slog.Attr) slog.Handler {
	return h
}

func (h *bundledLogHandler) WithGroup(string) slog.Handler {
	return h
}

func (h *bundledLogHandler) findEvent(event string) (bundledLogRecord, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, record := range h.records {
		if record.attrs["event"] == event {
			return record, true
		}
	}
	return bundledLogRecord{}, false
}

func slogValue(value slog.Value) any {
	value = value.Resolve()
	switch value.Kind() {
	case slog.KindString:
		return value.String()
	case slog.KindInt64:
		return value.Int64()
	case slog.KindUint64:
		return value.Uint64()
	case slog.KindBool:
		return value.Bool()
	case slog.KindDuration:
		return value.Duration()
	case slog.KindFloat64:
		return value.Float64()
	default:
		return value.Any()
	}
}

func TestMaterializeBundled_ColdMaterialize_EmitsCacheMiss(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	root := bundledCacheOverrideFixture(t)
	pluginDir, manifest, invByPath := bundledPluginFixture(t)
	requireBundledRuntimeBinary(t, pluginDir, manifest)
	contentDigest, shortDigest := requireBundledPayloadDigest(t, pluginDir, manifest, invByPath)
	logger, handler := bundledTestLogger()

	got, err := MaterializeBundled(logger)
	if err != nil {
		t.Fatalf("MaterializeBundled: %v", err)
	}
	dp := requireDiscoveredPlugin(t, got, manifest.Name)
	versionDir := pluginContentVersionDir(root, manifest.Name, manifest.Version, shortDigest)
	if dp.Source != SourceBundled {
		t.Fatalf("Source = %q, want %q", dp.Source, SourceBundled)
	}
	if dp.Dir != versionDir {
		t.Fatalf("Dir = %q, want %q", dp.Dir, versionDir)
	}

	miss, ok := handler.findEvent("cache-miss")
	if !ok {
		t.Fatalf("cache-miss event not emitted")
	}
	if _, ok := miss.attrs["duration_ms"]; !ok {
		t.Fatalf("cache-miss missing duration_ms: %#v", miss.attrs)
	}

	assertFileExists(t, filepath.Join(versionDir, "plugin.yaml"))
	assertFileExists(t, filepath.Join(versionDir, filepath.FromSlash(firstRelPathUnder(t, pluginDir, "docs/"))))
	assertFileExists(t, filepath.Join(versionDir, filepath.FromSlash(firstRelPathUnder(t, pluginDir, "bin/"))))

	marker, err := readMarker(versionDir)
	if err != nil {
		t.Fatalf("readMarker: %v", err)
	}
	if marker == nil {
		t.Fatalf("marker was not written")
	}
	if marker.Version != manifest.Version {
		t.Fatalf("marker version = %q, want %q", marker.Version, manifest.Version)
	}
	if marker.ContentDigest != contentDigest {
		t.Fatalf("marker content digest = %q, want %q", marker.ContentDigest, contentDigest)
	}
	if marker.LastUsedAt.IsZero() {
		t.Fatalf("marker last_used_at was not stamped")
	}

	data, err := dp.ReadFile("plugin.yaml")
	if err != nil {
		t.Fatalf("ReadFile(plugin.yaml): %v", err)
	}
	if len(data) == 0 {
		t.Fatalf("ReadFile(plugin.yaml) returned no data")
	}
}

func TestMaterializeBundled_WarmReuse_EmitsCacheHit(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	root := bundledCacheOverrideFixture(t)
	pluginDir, manifest, invByPath := bundledPluginFixture(t)
	requireBundledRuntimeBinary(t, pluginDir, manifest)
	_, shortDigest := requireBundledPayloadDigest(t, pluginDir, manifest, invByPath)

	firstLogger, _ := bundledTestLogger()
	if _, err := MaterializeBundled(firstLogger); err != nil {
		t.Fatalf("first MaterializeBundled: %v", err)
	}
	filename := filepath.Join(pluginContentVersionDir(root, manifest.Name, manifest.Version, shortDigest), "plugin.yaml")
	before, err := os.Stat(filename)
	if err != nil {
		t.Fatalf("stat before: %v", err)
	}
	time.Sleep(10 * time.Millisecond)

	secondLogger, secondHandler := bundledTestLogger()
	if _, err := MaterializeBundled(secondLogger); err != nil {
		t.Fatalf("second MaterializeBundled: %v", err)
	}
	if _, ok := secondHandler.findEvent("cache-hit"); !ok {
		t.Fatalf("cache-hit event not emitted")
	}
	if miss, ok := secondHandler.findEvent("cache-miss"); ok {
		t.Fatalf("unexpected cache-miss event on warm reuse: %#v", miss.attrs)
	}
	after, err := os.Stat(filename)
	if err != nil {
		t.Fatalf("stat after: %v", err)
	}
	if !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("file was rewritten: before %s after %s", before.ModTime(), after.ModTime())
	}
}

func TestMaterializeBundled_CorruptMarker_ReExtracts(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	root := bundledCacheOverrideFixture(t)
	pluginDir, manifest, invByPath := bundledPluginFixture(t)
	requireBundledRuntimeBinary(t, pluginDir, manifest)
	contentDigest, shortDigest := requireBundledPayloadDigest(t, pluginDir, manifest, invByPath)

	firstLogger, _ := bundledTestLogger()
	if _, err := MaterializeBundled(firstLogger); err != nil {
		t.Fatalf("first MaterializeBundled: %v", err)
	}

	versionDir := pluginContentVersionDir(root, manifest.Name, manifest.Version, shortDigest)
	if err := os.WriteFile(filepath.Join(versionDir, materializedMarkerName), []byte("{"), 0o644); err != nil {
		t.Fatalf("corrupt marker: %v", err)
	}

	secondLogger, secondHandler := bundledTestLogger()
	dp, err := materializeOne(secondLogger, pluginDir, manifest, invByPath)
	if err != nil {
		t.Fatalf("materializeOne with corrupt marker: %v", err)
	}
	if dp.Dir != versionDir {
		t.Fatalf("Dir = %q, want %q", dp.Dir, versionDir)
	}
	if _, ok := secondHandler.findEvent("cache-miss"); !ok {
		t.Fatalf("cache-miss event not emitted after corrupt marker")
	}

	marker, err := readMarker(versionDir)
	if err != nil {
		t.Fatalf("readMarker repaired marker: %v", err)
	}
	if marker == nil {
		t.Fatalf("marker was not repaired")
	}
	valid, mismatch, err := materializedCacheValid(pluginDir, manifest, versionDir, marker, invByPath, contentDigest)
	if err != nil {
		t.Fatalf("materializedCacheValid repaired cache: %v", err)
	}
	if !valid || mismatch {
		t.Fatalf("repaired cache validation valid=%v mismatch=%v, want valid cache", valid, mismatch)
	}
}

func TestMaterializedCacheValid_SampledMode_DetectsBinaryTamper(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	t.Setenv("WEFT_BUNDLED_CACHE_VALIDATION", bundledCacheValidationSampled)
	fixture := requireMaterializedCacheFixture(t)

	flipBytePreservingSize(t, runtimeBinaryDiskPath(t, fixture.pluginDir, fixture.versionDir, fixture.manifest))

	valid, mismatch, err := materializedCacheValid(fixture.pluginDir, fixture.manifest, fixture.versionDir, fixture.marker, fixture.invByPath, fixture.contentDigest)
	if err != nil {
		t.Fatalf("materializedCacheValid: %v", err)
	}
	if valid || !mismatch {
		t.Fatalf("tampered binary validation valid=%v mismatch=%v, want valid=false mismatch=true", valid, mismatch)
	}
}

func TestMaterializedCacheValid_FullMode_DetectsSameSizeTamper(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	t.Setenv("WEFT_BUNDLED_CACHE_VALIDATION", bundledCacheValidationFull)
	fixture := requireMaterializedCacheFixture(t)
	tamperedPath := firstInventoryBackedNonBinaryPath(t, fixture.pluginDir, fixture.manifest, fixture.invByPath)

	flipBytePreservingSize(t, cachedDiskPath(t, fixture.pluginDir, fixture.versionDir, tamperedPath))

	valid, mismatch, err := materializedCacheValid(fixture.pluginDir, fixture.manifest, fixture.versionDir, fixture.marker, fixture.invByPath, fixture.contentDigest)
	if err != nil {
		t.Fatalf("materializedCacheValid: %v", err)
	}
	if valid || !mismatch {
		t.Fatalf("tampered non-binary validation valid=%v mismatch=%v, want valid=false mismatch=true", valid, mismatch)
	}
}

func TestMaterializedCacheValid_SizeMode_TrustsNonBinaryButCatchesBinary(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	t.Setenv("WEFT_BUNDLED_CACHE_VALIDATION", bundledCacheValidationSize)
	fixture := requireMaterializedCacheFixture(t)
	tamperedPath := firstInventoryBackedNonBinaryPath(t, fixture.pluginDir, fixture.manifest, fixture.invByPath)

	flipBytePreservingSize(t, cachedDiskPath(t, fixture.pluginDir, fixture.versionDir, tamperedPath))

	valid, mismatch, err := materializedCacheValid(fixture.pluginDir, fixture.manifest, fixture.versionDir, fixture.marker, fixture.invByPath, fixture.contentDigest)
	if err != nil {
		t.Fatalf("materializedCacheValid non-binary: %v", err)
	}
	if !valid || mismatch {
		t.Fatalf("size-mode non-binary validation valid=%v mismatch=%v, want valid=true mismatch=false", valid, mismatch)
	}

	flipBytePreservingSize(t, runtimeBinaryDiskPath(t, fixture.pluginDir, fixture.versionDir, fixture.manifest))

	valid, mismatch, err = materializedCacheValid(fixture.pluginDir, fixture.manifest, fixture.versionDir, fixture.marker, fixture.invByPath, fixture.contentDigest)
	if err != nil {
		t.Fatalf("materializedCacheValid binary: %v", err)
	}
	if valid || !mismatch {
		t.Fatalf("size-mode binary validation valid=%v mismatch=%v, want valid=false mismatch=true", valid, mismatch)
	}
}

func TestSelectRehashSample_DeterministicAndReducesWork(t *testing.T) {
	paths := []string{
		"staged/plugin/a.txt",
		"staged/plugin/b.txt",
		"staged/plugin/c.txt",
		"staged/plugin/d.txt",
		"staged/plugin/e.txt",
		"staged/plugin/f.txt",
		"staged/plugin/g.txt",
		"staged/plugin/h.txt",
	}
	digestA := strings.Repeat("0", 64)
	digestB := "0000000000000001" + strings.Repeat("0", 48)

	first := selectRehashSample(paths, digestA, bundledCacheValidationSampleFraction)
	second := selectRehashSample(paths, digestA, bundledCacheValidationSampleFraction)
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("sample changed for identical inputs: %#v vs %#v", first, second)
	}
	if len(first) == 0 || len(first) >= len(paths) {
		t.Fatalf("sample size = %d for %d paths, want non-zero reduced sample", len(first), len(paths))
	}

	third := selectRehashSample(paths, digestA, bundledCacheValidationSampleFraction)
	if !reflect.DeepEqual(first, third) {
		t.Fatalf("sample was not stable across calls: %#v vs %#v", first, third)
	}

	different := selectRehashSample(paths, digestB, bundledCacheValidationSampleFraction)
	if reflect.DeepEqual(first, different) {
		t.Fatalf("sample did not change when content digest changed: %#v", first)
	}
}

func TestMaterializedCacheValid_SampledModeHashesFewerFilesThanFull(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	fixture := requireMaterializedCacheFixture(t)

	fileSHA256CallCount.Store(0)
	fileSHA256CountActive.Store(true)
	t.Cleanup(func() {
		fileSHA256CountActive.Store(false)
		fileSHA256CallCount.Store(0)
	})

	t.Setenv("WEFT_BUNDLED_CACHE_VALIDATION", bundledCacheValidationFull)
	valid, mismatch, err := materializedCacheValid(fixture.pluginDir, fixture.manifest, fixture.versionDir, fixture.marker, fixture.invByPath, fixture.contentDigest)
	if err != nil {
		t.Fatalf("full materializedCacheValid: %v", err)
	}
	if !valid || mismatch {
		t.Fatalf("full validation valid=%v mismatch=%v, want valid cache", valid, mismatch)
	}
	fullCount := fileSHA256CallCount.Load()

	fileSHA256CallCount.Store(0)
	t.Setenv("WEFT_BUNDLED_CACHE_VALIDATION", bundledCacheValidationSampled)
	valid, mismatch, err = materializedCacheValid(fixture.pluginDir, fixture.manifest, fixture.versionDir, fixture.marker, fixture.invByPath, fixture.contentDigest)
	if err != nil {
		t.Fatalf("sampled materializedCacheValid: %v", err)
	}
	if !valid || mismatch {
		t.Fatalf("sampled validation valid=%v mismatch=%v, want valid cache", valid, mismatch)
	}
	sampledCount := fileSHA256CallCount.Load()

	if sampledCount <= 0 || fullCount <= sampledCount {
		t.Fatalf("fileSHA256 calls full=%d sampled=%d, want sampled > 0 and sampled < full", fullCount, sampledCount)
	}
}

func TestMaterializeBundled_StaleReplace_DeletesPriorVersion(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	root := bundledCacheOverrideFixture(t)
	pluginDir, manifest, invByPath := bundledPluginFixture(t)
	requireBundledRuntimeBinary(t, pluginDir, manifest)
	_, shortDigest := requireBundledPayloadDigest(t, pluginDir, manifest, invByPath)
	nameDir := pluginNameDir(root, manifest.Name)

	oldVersion := "0.0.1-old"
	oldDir := filepath.Join(nameDir, oldVersion)
	if err := os.MkdirAll(oldDir, 0o755); err != nil {
		t.Fatalf("MkdirAll(oldDir): %v", err)
	}
	if err := os.WriteFile(filepath.Join(oldDir, "dummy.txt"), []byte("old"), 0o644); err != nil {
		t.Fatalf("WriteFile(dummy): %v", err)
	}
	if err := writeMarker(oldDir, &materializedMarker{
		Version:       oldVersion,
		ContentDigest: strings.Repeat("a", 64),
		LastUsedAt:    time.Now().Add(-30 * 24 * time.Hour),
		Checksums:     map[string]string{"dummy.txt": "old"},
	}); err != nil {
		t.Fatalf("writeMarker(old): %v", err)
	}

	recentVersion := "0.0.2-recent"
	recentDir := filepath.Join(nameDir, recentVersion)
	if err := os.MkdirAll(recentDir, 0o755); err != nil {
		t.Fatalf("MkdirAll(recentDir): %v", err)
	}
	if err := os.WriteFile(filepath.Join(recentDir, "dummy.txt"), []byte("recent"), 0o644); err != nil {
		t.Fatalf("WriteFile(recent dummy): %v", err)
	}
	if err := writeMarker(recentDir, &materializedMarker{
		Version:       recentVersion,
		ContentDigest: strings.Repeat("b", 64),
		LastUsedAt:    time.Now(),
		Checksums:     map[string]string{"dummy.txt": "recent"},
	}); err != nil {
		t.Fatalf("writeMarker(recent): %v", err)
	}

	logger, handler := bundledTestLogger()
	if _, err := MaterializeBundled(logger); err != nil {
		t.Fatalf("MaterializeBundled: %v", err)
	}
	stale, ok := handler.findEvent("stale-artifact-replacement")
	if !ok {
		t.Fatalf("stale-artifact-replacement event not emitted")
	}
	if stale.attrs["prior_version"] != oldVersion {
		t.Fatalf("prior_version = %#v, want %q", stale.attrs["prior_version"], oldVersion)
	}
	currentDir := pluginContentVersionDir(root, manifest.Name, manifest.Version, shortDigest)
	currentDirName := filepath.Base(currentDir)
	if stale.attrs["new_version"] != currentDirName {
		t.Fatalf("new_version = %#v, want %q", stale.attrs["new_version"], currentDirName)
	}
	if _, err := os.Stat(oldDir); !os.IsNotExist(err) {
		t.Fatalf("old version dir still exists or stat failed unexpectedly: %v", err)
	}
	assertFileExists(t, filepath.Join(recentDir, "dummy.txt"))

	assertFileExists(t, filepath.Join(currentDir, "plugin.yaml"))
	marker, err := readMarker(currentDir)
	if err != nil {
		t.Fatalf("readMarker(current): %v", err)
	}
	if marker == nil || marker.Version != manifest.Version {
		t.Fatalf("current marker = %#v, want version %q", marker, manifest.Version)
	}
}

func TestMaterializeBundled_Override_EmitsCacheOverride(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	root := bundledCacheOverrideFixture(t)
	pluginDir, manifest, invByPath := bundledPluginFixture(t)
	requireBundledRuntimeBinary(t, pluginDir, manifest)
	_, shortDigest := requireBundledPayloadDigest(t, pluginDir, manifest, invByPath)
	logger, handler := bundledTestLogger()

	got, err := MaterializeBundled(logger)
	if err != nil {
		t.Fatalf("MaterializeBundled: %v", err)
	}
	dp := requireDiscoveredPlugin(t, got, manifest.Name)
	override, ok := handler.findEvent("cache-override")
	if !ok {
		t.Fatalf("cache-override event not emitted")
	}
	defaultRoot, _ := override.attrs["default_root"].(string)
	overrideRoot, _ := override.attrs["override_root"].(string)
	if defaultRoot == "" || overrideRoot == "" {
		t.Fatalf("cache-override missing roots: %#v", override.attrs)
	}
	if defaultRoot == overrideRoot {
		t.Fatalf("default_root and override_root unexpectedly match: %q", defaultRoot)
	}
	if overrideRoot != root {
		t.Fatalf("override_root = %q, want %q", overrideRoot, root)
	}
	if rel, err := filepath.Rel(root, dp.Dir); err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		t.Fatalf("Dir %q was not materialized under override root %q (rel=%q, err=%v)", dp.Dir, root, rel, err)
	}
	wantDir := pluginContentVersionDir(root, manifest.Name, manifest.Version, shortDigest)
	if dp.Dir != wantDir {
		t.Fatalf("Dir = %q, want %q", dp.Dir, wantDir)
	}
}

func TestMaterializeBundled_ChecksumFailure_EmitsEventAndErrors(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	root := bundledCacheOverrideFixture(t)
	pluginDir, manifest, invByPath := bundledPluginFixture(t)

	files, err := stagedPluginFilePaths(pluginDir)
	if err != nil {
		t.Fatalf("stagedPluginFilePaths: %v", err)
	}
	if len(files) == 0 {
		t.Fatalf("no staged files found")
	}
	binaryPath, hasRuntimeBinary, err := bundledRuntimeBinaryFSPath(pluginDir, manifest)
	if err != nil {
		t.Fatalf("bundledRuntimeBinaryFSPath: %v", err)
	}
	badPath := ""
	for _, file := range files {
		if hasRuntimeBinary && file == binaryPath {
			continue
		}
		if _, ok := invByPath[file]; ok {
			badPath = file
			break
		}
	}
	if badPath == "" {
		t.Fatalf("no inventory-backed staged file found")
	}
	badInventory := copyInventory(invByPath)
	entry := badInventory[badPath]
	entry.SHA256 = "bad-checksum"
	badInventory[badPath] = entry
	_, badShortDigest := requireBundledPayloadDigest(t, pluginDir, manifest, badInventory)

	logger, handler := bundledTestLogger()
	if _, err := materializeOne(logger, pluginDir, manifest, badInventory); err == nil {
		t.Fatalf("materializeOne succeeded with bad inventory")
	}
	failure, ok := handler.findEvent("checksum-failure")
	if !ok {
		t.Fatalf("checksum-failure event not emitted")
	}
	if failure.attrs["path"] != badPath {
		t.Fatalf("checksum path = %#v, want %q", failure.attrs["path"], badPath)
	}
	if failure.attrs["expected"] != "bad-checksum" {
		t.Fatalf("expected checksum = %#v, want bad-checksum", failure.attrs["expected"])
	}
	if actual, _ := failure.attrs["actual"].(string); actual == "" || actual == "bad-checksum" {
		t.Fatalf("actual checksum not recorded correctly: %#v", failure.attrs["actual"])
	}

	versionDir := pluginContentVersionDir(root, manifest.Name, manifest.Version, badShortDigest)
	if _, err := os.Stat(versionDir); !os.IsNotExist(err) {
		t.Fatalf("version dir committed despite checksum failure: %v", err)
	}
	marker, err := readMarker(versionDir)
	if err != nil {
		t.Fatalf("readMarker after checksum failure: %v", err)
	}
	if marker != nil {
		t.Fatalf("marker committed despite checksum failure: %#v", marker)
	}
}

func TestMaterializeBundled_ConcurrentSafe(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	root := bundledCacheOverrideFixture(t)
	pluginDir, manifest, invByPath := bundledPluginFixture(t)
	requireBundledRuntimeBinary(t, pluginDir, manifest)
	contentDigest, shortDigest := requireBundledPayloadDigest(t, pluginDir, manifest, invByPath)
	logger, _ := bundledTestLogger()

	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := MaterializeBundled(logger)
			if err != nil {
				errs <- err
				return
			}
			for _, dp := range got {
				if dp.Manifest != nil && dp.Manifest.Name == manifest.Name {
					return
				}
			}
			errs <- fmt.Errorf("discovered plugin %q not found", manifest.Name)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent MaterializeBundled: %v", err)
		}
	}

	nameDir := pluginNameDir(root, manifest.Name)
	entries, err := os.ReadDir(nameDir)
	if err != nil {
		t.Fatalf("ReadDir(nameDir): %v", err)
	}
	var versions []string
	for _, entry := range entries {
		if entry.IsDir() && !strings.HasPrefix(entry.Name(), ".tmp-extract-") {
			versions = append(versions, entry.Name())
		}
	}
	sort.Strings(versions)
	versionDir := pluginContentVersionDir(root, manifest.Name, manifest.Version, shortDigest)
	versionDirName := filepath.Base(versionDir)
	if len(versions) != 1 || versions[0] != versionDirName {
		t.Fatalf("committed versions = %#v, want only %q", versions, versionDirName)
	}

	marker, err := readMarker(versionDir)
	if err != nil {
		t.Fatalf("readMarker: %v", err)
	}
	if marker == nil {
		t.Fatalf("marker was not written")
	}
	valid, mismatch, err := materializedCacheValid(pluginDir, manifest, versionDir, marker, invByPath, contentDigest)
	if err != nil {
		t.Fatalf("materializedCacheValid: %v", err)
	}
	if !valid || mismatch {
		t.Fatalf("cache validation valid=%v mismatch=%v, want valid cache", valid, mismatch)
	}
	if info, err := os.Stat(bundledLockPath(root, manifest.Name)); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("expected a retained regular lock file: %v, %v", info, err)
	}
}

func TestMaterializeBundled_ConcurrentMixedBuild_NoThrash(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	root := bundledCacheOverrideFixture(t)
	pluginDir, manifest, invByPath := bundledPluginFixture(t)
	requireBundledRuntimeBinary(t, pluginDir, manifest)
	contentDigest, shortDigest := requireBundledPayloadDigest(t, pluginDir, manifest, invByPath)

	nameDir := pluginNameDir(root, manifest.Name)
	seededDigest := strings.Repeat("d", 64)
	seededDirName := manifest.Version + "-" + strings.Repeat("d", bundledPayloadDigestShort)
	seededDir := filepath.Join(nameDir, seededDirName)
	seededBinary := filepath.Join(seededDir, filepath.FromSlash(manifest.Binary))
	if err := os.MkdirAll(filepath.Dir(seededBinary), 0o755); err != nil {
		t.Fatalf("MkdirAll(seeded binary dir): %v", err)
	}
	if err := os.WriteFile(seededBinary, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("WriteFile(seeded binary): %v", err)
	}
	if err := writeMarker(seededDir, &materializedMarker{
		Version:       manifest.Version,
		ContentDigest: seededDigest,
		LastUsedAt:    time.Now(),
		Checksums:     map[string]string{"bin/dummy": seededDigest},
	}); err != nil {
		t.Fatalf("writeMarker(seeded): %v", err)
	}

	watchDone := make(chan struct{})
	watchErr := make(chan error, 1)
	go func() {
		ticker := time.NewTicker(time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-watchDone:
				return
			case <-ticker.C:
				if _, err := os.Stat(seededBinary); err != nil {
					select {
					case watchErr <- fmt.Errorf("seeded sibling stat failed during materialization: %w", err):
					default:
					}
					return
				}
				if _, err := os.ReadFile(filepath.Join(seededDir, materializedMarkerName)); err != nil {
					select {
					case watchErr <- fmt.Errorf("seeded sibling marker read failed during materialization: %w", err):
					default:
					}
					return
				}
			}
		}
	}()

	logger, _ := bundledTestLogger()
	currentDir := pluginContentVersionDir(root, manifest.Name, manifest.Version, shortDigest)
	const workers = 2
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			dp, err := materializeOne(logger, pluginDir, manifest, invByPath)
			if err != nil {
				errs <- err
				return
			}
			if dp.Dir != currentDir {
				errs <- fmt.Errorf("Dir = %q, want %q", dp.Dir, currentDir)
			}
		}()
	}
	wg.Wait()
	close(watchDone)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent materializeOne: %v", err)
		}
	}
	select {
	case err := <-watchErr:
		t.Fatal(err)
	default:
	}

	dirs := contentDirsUnder(t, nameDir)
	wantDirs := []string{filepath.Base(currentDir), seededDirName}
	sort.Strings(wantDirs)
	if strings.Join(dirs, "\n") != strings.Join(wantDirs, "\n") {
		t.Fatalf("content dirs = %#v, want %#v", dirs, wantDirs)
	}

	currentMarker, err := readMarker(currentDir)
	if err != nil {
		t.Fatalf("readMarker(current): %v", err)
	}
	if currentMarker == nil || currentMarker.ContentDigest != contentDigest {
		t.Fatalf("current marker = %#v, want content digest %q", currentMarker, contentDigest)
	}
	seededMarker, err := readMarker(seededDir)
	if err != nil {
		t.Fatalf("readMarker(seeded): %v", err)
	}
	if seededMarker == nil || seededMarker.ContentDigest != seededDigest {
		t.Fatalf("seeded marker = %#v, want content digest %q", seededMarker, seededDigest)
	}
	assertFileExists(t, seededBinary)

	rerunLogger, rerunHandler := bundledTestLogger()
	if _, err := materializeOne(rerunLogger, pluginDir, manifest, invByPath); err != nil {
		t.Fatalf("rerun materializeOne: %v", err)
	}
	if _, ok := rerunHandler.findEvent("cache-hit"); !ok {
		t.Fatalf("cache-hit event not emitted on rerun")
	}
	if miss, ok := rerunHandler.findEvent("cache-miss"); ok {
		t.Fatalf("unexpected cache-miss event on rerun: %#v", miss.attrs)
	}
}

func TestBundledPayloadDigest_StableAndPayloadSensitive(t *testing.T) {
	pluginDir, manifest, invByPath := bundledPluginFixture(t)

	full1, short1 := requireBundledPayloadDigest(t, pluginDir, manifest, invByPath)
	full2, short2 := requireBundledPayloadDigest(t, pluginDir, manifest, invByPath)
	if full1 != full2 || short1 != short2 {
		t.Fatalf("digest changed for identical inputs: %q/%q vs %q/%q", full1, short1, full2, short2)
	}
	if len(short1) != bundledPayloadDigestShort || short1 != full1[:bundledPayloadDigestShort] {
		t.Fatalf("short digest = %q, want %d-char prefix of %q", short1, bundledPayloadDigestShort, full1)
	}

	keys := make([]string, 0, len(invByPath))
	for key := range invByPath {
		keys = append(keys, key)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(keys)))
	reordered := make(map[string]bundled.Entry, len(invByPath))
	for _, key := range keys {
		reordered[key] = invByPath[key]
	}
	fullReordered, shortReordered := requireBundledPayloadDigest(t, pluginDir, manifest, reordered)
	if fullReordered != full1 || shortReordered != short1 {
		t.Fatalf("digest depends on inventory map insertion order: %q/%q vs %q/%q", fullReordered, shortReordered, full1, short1)
	}

	changed := copyInventory(invByPath)
	changedPath := firstInventoryBackedNonBinaryPath(t, pluginDir, manifest, invByPath)
	entry := changed[changedPath]
	entry.SHA256 = strings.Repeat("0", 64)
	if entry.SHA256 == invByPath[changedPath].SHA256 {
		entry.SHA256 = strings.Repeat("f", 64)
	}
	changed[changedPath] = entry
	fullChanged, _ := requireBundledPayloadDigest(t, pluginDir, manifest, changed)
	if fullChanged == full1 {
		t.Fatalf("digest did not change after SHA change for %q", changedPath)
	}
}

func TestBundledFileSHA256_CachesResult(t *testing.T) {
	pluginDir, manifest, _ := bundledPluginFixture(t)
	requireBundledRuntimeBinary(t, pluginDir, manifest)
	fsPath, ok, err := bundledRuntimeBinaryFSPath(pluginDir, manifest)
	if err != nil {
		t.Fatalf("bundledRuntimeBinaryFSPath: %v", err)
	}
	if !ok {
		bundledprereq.FailMissingArtifact(t, path.Join(bundledStagedRoot, pluginDir, "bin", "weft-local"))
	}

	bundledFileSHACache.Delete(fsPath)
	t.Cleanup(func() {
		bundledFileSHACache.Delete(fsPath)
	})

	sha1, size1, err := bundledFileSHA256(fsPath)
	if err != nil {
		t.Fatalf("first bundledFileSHA256: %v", err)
	}
	sha2, size2, err := bundledFileSHA256(fsPath)
	if err != nil {
		t.Fatalf("second bundledFileSHA256: %v", err)
	}
	if sha1 != sha2 || size1 != size2 {
		t.Fatalf("cached SHA result changed: %s/%d vs %s/%d", sha1, size1, sha2, size2)
	}

	cached, ok := bundledFileSHACache.Load(fsPath)
	if !ok {
		t.Fatalf("bundledFileSHACache missing entry for %q", fsPath)
	}
	result := cached.(bundledSHAResult)
	if result.sha != sha1 || result.size != size1 || result.err != nil {
		t.Fatalf("cached result = %#v, want sha=%s size=%d err=nil", result, sha1, size1)
	}
}

// TestDedupeStagedByName_SkipsShadowedBundle proves the dedup seam that
// MaterializeBundled relies on: when two staged directories declare the same
// manifest.Name, only the first (lowest dirName, which sorts first) survives and
// the shadowed sibling is dropped — so MaterializeBundled never runs a redundant
// materializeOne for it. This is the unit-level proof of the
// no-redundant-materialize-for-shadowed-bundle acceptance criterion.
func TestDedupeStagedByName_SkipsShadowedBundle(t *testing.T) {
	staged := []bundledStagedPlugin{
		{dirName: "weft-local", manifest: &Manifest{Name: "weft-local", Version: "1.0.0"}},
		{dirName: "weft-local-shadow", manifest: &Manifest{Name: "weft-local", Version: "1.0.0"}},
		{dirName: "other", manifest: &Manifest{Name: "other", Version: "1.0.0"}},
	}

	logger, handler := bundledTestLogger()
	got := dedupeStagedByName(logger, staged)

	if len(got) != 2 {
		t.Fatalf("deduped length = %d, want 2 (one per unique name)", len(got))
	}
	counts := make(map[string]int)
	for _, plugin := range got {
		counts[plugin.manifest.Name]++
	}
	for name, n := range counts {
		if n != 1 {
			t.Errorf("name %q appears %d times after dedup; want unique-by-name", name, n)
		}
	}
	// The survivor for the duplicated name must be the first (lowest dirName)
	// entry — the one the boot loader selects.
	var survivor string
	for _, plugin := range got {
		if plugin.manifest.Name == "weft-local" {
			survivor = plugin.dirName
		}
	}
	if survivor != "weft-local" {
		t.Errorf("surviving weft-local dir = %q, want %q (lowest dirName)", survivor, "weft-local")
	}
	// The shadowed sibling must be reported as skipped — proving it is excluded
	// from the materialization loop rather than redundantly materialized.
	if !loggedShadowedDir(handler, "weft-local-shadow") {
		t.Errorf("shadowed dir weft-local-shadow was not logged as skipped")
	}
}

// loggedShadowedDir reports whether the handler recorded a warning naming the
// given shadowed_dir attribute.
func loggedShadowedDir(handler *bundledLogHandler, dir string) bool {
	handler.mu.Lock()
	defer handler.mu.Unlock()
	for _, record := range handler.records {
		if record.attrs["shadowed_dir"] == dir {
			return true
		}
	}
	return false
}

func bundledTestLogger() (*slog.Logger, *bundledLogHandler) {
	handler := &bundledLogHandler{}
	return slog.New(handler), handler
}

func bundledPluginFixture(t *testing.T) (string, *Manifest, map[string]bundled.Entry) {
	t.Helper()

	entries, aggregateSize, err := bundled.Inventory()
	if err != nil {
		t.Fatalf("bundled.Inventory: %v", err)
	}
	if aggregateSize > bundled.MaxAggregateBytes {
		t.Fatalf("aggregate size %d exceeds maximum %d", aggregateSize, bundled.MaxAggregateBytes)
	}
	invByPath := make(map[string]bundled.Entry, len(entries))
	pluginDirs := make(map[string]struct{})
	for _, entry := range entries {
		invByPath[entry.Path] = entry
		parts := strings.Split(entry.Path, "/")
		if len(parts) >= 3 && parts[0] == bundledStagedRoot {
			pluginDirs[parts[1]] = struct{}{}
		}
	}

	staged := make([]bundledStagedPlugin, 0, len(pluginDirs))
	for pluginDir := range pluginDirs {
		data, err := bundled.FS.ReadFile(path.Join(bundledStagedRoot, pluginDir, "plugin.yaml"))
		if err != nil {
			t.Fatalf("ReadFile(plugin.yaml): %v", err)
		}
		manifest, err := ParseManifest(data)
		if err != nil {
			t.Fatalf("ParseManifest: %v", err)
		}
		staged = append(staged, bundledStagedPlugin{dirName: pluginDir, manifest: manifest})
	}
	sort.SliceStable(staged, func(i, j int) bool {
		if staged[i].manifest.Name == staged[j].manifest.Name {
			return staged[i].dirName < staged[j].dirName
		}
		return staged[i].manifest.Name < staged[j].manifest.Name
	})
	if len(staged) == 0 {
		t.Fatalf("no bundled staged plugins found")
	}
	return staged[0].dirName, staged[0].manifest, invByPath
}

type materializedCacheFixture struct {
	pluginDir     string
	manifest      *Manifest
	invByPath     map[string]bundled.Entry
	versionDir    string
	marker        *materializedMarker
	contentDigest string
}

func requireMaterializedCacheFixture(t *testing.T) materializedCacheFixture {
	t.Helper()

	root := bundledCacheOverrideFixture(t)
	pluginDir, manifest, invByPath := bundledPluginFixture(t)
	requireBundledRuntimeBinary(t, pluginDir, manifest)
	contentDigest, shortDigest := requireBundledPayloadDigest(t, pluginDir, manifest, invByPath)

	logger, _ := bundledTestLogger()
	if _, err := materializeOne(logger, pluginDir, manifest, invByPath); err != nil {
		t.Fatalf("materializeOne: %v", err)
	}

	versionDir := pluginContentVersionDir(root, manifest.Name, manifest.Version, shortDigest)
	marker, err := readMarker(versionDir)
	if err != nil {
		t.Fatalf("readMarker: %v", err)
	}
	if marker == nil {
		t.Fatalf("marker was not written")
	}
	return materializedCacheFixture{
		pluginDir:     pluginDir,
		manifest:      manifest,
		invByPath:     invByPath,
		versionDir:    versionDir,
		marker:        marker,
		contentDigest: contentDigest,
	}
}

func requireBundledRuntimeBinary(t *testing.T, pluginDir string, manifest *Manifest) {
	t.Helper()
	present, binaryPath, err := bundledRuntimeBinaryPresent(pluginDir, manifest)
	if err != nil {
		t.Fatalf("bundledRuntimeBinaryPresent: %v", err)
	}
	if !present {
		bundledprereq.FailMissingArtifact(t, binaryPath)
	}
}

func requireDiscoveredPlugin(t *testing.T, got []DiscoveredPlugin, name string) DiscoveredPlugin {
	t.Helper()
	for _, dp := range got {
		if dp.Manifest != nil && dp.Manifest.Name == name {
			return dp
		}
	}
	t.Fatalf("discovered plugin %q not found in %d results", name, len(got))
	return DiscoveredPlugin{}
}

func firstRelPathUnder(t *testing.T, pluginDir, prefix string) string {
	t.Helper()
	files, err := stagedPluginFilePaths(pluginDir)
	if err != nil {
		t.Fatalf("stagedPluginFilePaths: %v", err)
	}
	for _, fsPath := range files {
		rel, err := stagedRelativePath(pluginDir, fsPath)
		if err != nil {
			t.Fatalf("stagedRelativePath: %v", err)
		}
		if strings.HasPrefix(rel, prefix) {
			return rel
		}
	}
	t.Fatalf("no staged path under %q", prefix)
	return ""
}

func firstInventoryBackedNonBinaryPath(t *testing.T, pluginDir string, manifest *Manifest, invByPath map[string]bundled.Entry) string {
	t.Helper()
	files, err := stagedPluginFilePaths(pluginDir)
	if err != nil {
		t.Fatalf("stagedPluginFilePaths: %v", err)
	}
	binaryPath, hasRuntimeBinary, err := bundledRuntimeBinaryFSPath(pluginDir, manifest)
	if err != nil {
		t.Fatalf("bundledRuntimeBinaryFSPath: %v", err)
	}
	for _, file := range files {
		if hasRuntimeBinary && file == binaryPath {
			continue
		}
		if _, ok := invByPath[file]; ok {
			return file
		}
	}
	t.Fatalf("no inventory-backed non-binary staged file found")
	return ""
}

func runtimeBinaryDiskPath(t *testing.T, pluginDir, versionDir string, manifest *Manifest) string {
	t.Helper()
	fsPath, ok, err := bundledRuntimeBinaryFSPath(pluginDir, manifest)
	if err != nil {
		t.Fatalf("bundledRuntimeBinaryFSPath: %v", err)
	}
	if !ok {
		t.Fatalf("bundled runtime binary path was not configured")
	}
	return cachedDiskPath(t, pluginDir, versionDir, fsPath)
}

func cachedDiskPath(t *testing.T, pluginDir, versionDir, fsPath string) string {
	t.Helper()
	rel, err := stagedRelativePath(pluginDir, fsPath)
	if err != nil {
		t.Fatalf("stagedRelativePath: %v", err)
	}
	return filepath.Join(versionDir, filepath.FromSlash(rel))
}

func flipBytePreservingSize(t *testing.T, filename string) {
	t.Helper()
	data, err := os.ReadFile(filename)
	if err != nil {
		t.Fatalf("ReadFile(%q): %v", filename, err)
	}
	if len(data) == 0 {
		t.Fatalf("cannot flip empty file %q", filename)
	}
	data[0] ^= 0xff
	// filename is always a test-controlled path under t.TempDir(); the tamper
	// rewrite preserves the original size so the size-trust fast path is exercised.
	if err := os.WriteFile(filename, data, 0o600); err != nil { //nolint:gosec // G703: test-controlled path under t.TempDir()
		t.Fatalf("WriteFile(%q): %v", filename, err)
	}
}

func requireBundledPayloadDigest(t *testing.T, pluginDir string, manifest *Manifest, invByPath map[string]bundled.Entry) (string, string) {
	t.Helper()
	full, short, err := bundledPayloadDigest(pluginDir, manifest, invByPath)
	if err != nil {
		t.Fatalf("bundledPayloadDigest: %v", err)
	}
	return full, short
}

func contentDirsUnder(t *testing.T, nameDir string) []string {
	t.Helper()
	entries, err := os.ReadDir(nameDir)
	if err != nil {
		t.Fatalf("ReadDir(%q): %v", nameDir, err)
	}
	var dirs []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() && !strings.HasPrefix(name, ".tmp-extract-") && !strings.HasSuffix(name, ".lock") {
			dirs = append(dirs, name)
		}
	}
	sort.Strings(dirs)
	return dirs
}

func assertFileExists(t *testing.T, filename string) {
	t.Helper()
	info, err := os.Stat(filename)
	if err != nil {
		t.Fatalf("Stat(%q): %v", filename, err)
	}
	if info.IsDir() {
		t.Fatalf("%q is a directory, want file", filename)
	}
}

func copyInventory(in map[string]bundled.Entry) map[string]bundled.Entry {
	out := make(map[string]bundled.Entry, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}
