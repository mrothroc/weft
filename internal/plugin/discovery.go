package plugin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"wefthq.dev/weft/internal/plugin/bundled"
)

const (
	SourceProject   = "project"
	SourceUser      = "user"
	SourceEmbedded  = "embedded"
	SourceBundled   = "bundled"
	SourceInstalled = "installed" // installed binary plugin (plugin.json registry)
)

// DiscoveredPlugin represents a plugin found on disk or embedded in the binary.
type DiscoveredPlugin struct {
	Manifest    *Manifest
	Dir         string            // absolute path to plugin directory (empty for embedded)
	Source      string            // SourceProject, SourceUser, SourceEmbedded, or SourceInstalled
	PackageJSON *PackageManifest  // non-nil when discovered from plugin.json
	Env         map[string]string // extra env vars to pass to the plugin process at spawn time
	// BlockedEnv lists environment variables that must be removed from the
	// inherited parent environment before the plugin process is spawned.
	// Used to enforce least-privilege scoping of operator credentials: if a
	// plugin's manifest does not declare consumes_credentials, the loader
	// adds the credential env-var names here so they cannot leak via the
	// stdio transport's os.Environ() inheritance.
	BlockedEnv []string
	ReadFile   func(string) ([]byte, error)
	// The missing bundle's declaration travels only on its metadata stub.
	missingBundledRuntime *Manifest
}

// Discover scans plugin directories and returns all discovered plugins.
// Project-local plugins (projectRoot/.weft/plugins/) take precedence over
// user-global plugins (~/.weft/plugins/) with the same name.
// By default, invalid plugins are logged and skipped. Set strict=true to
// fail on the first error. Duplicate names within one source always fail discovery.
func Discover(projectRoot string, strict ...bool) ([]DiscoveredPlugin, error) {
	failFast := len(strict) > 0 && strict[0]
	seen := make(map[string]bool)
	var result []DiscoveredPlugin

	// Scan project-local plugins first.
	if projectRoot != "" {
		projectPluginsDir := projectPluginDirectory(projectRoot)
		found, err := scanPluginDir(projectPluginsDir, SourceProject, failFast)
		if err != nil {
			return nil, err
		}
		for _, dp := range found {
			if dp.Manifest == nil || seen[dp.Manifest.Name] {
				continue
			}
			seen[dp.Manifest.Name] = true
			result = append(result, dp)
		}
	}

	// Scan user-global plugins.
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("determining home directory: %w", err)
	}
	userPluginsDir := UserPluginDirectory(home)
	found, err := scanPluginDir(userPluginsDir, SourceUser, failFast)
	if err != nil {
		return nil, err
	}
	for _, dp := range found {
		if dp.Manifest == nil || seen[dp.Manifest.Name] {
			continue
		}
		seen[dp.Manifest.Name] = true
		result = append(result, dp)
	}

	return result, nil
}

// DiscoverAllIncludingDisabled explicitly opts out of enablement policy for static
// inventories, including disabled entries. Runtime loaders must use DiscoverEnabled.
// It returns plugins in descending precedence order:
//
//  1. Disk plugins: project-local → user-global → installed
//  2. Bundled binary plugins (materialized from the embedded binary cache)
//  3. Embedded metadata stubs (lowest; used only when no disk or bundled
//     plugin of the same name is present)
//
// v10 P3: bundled > embedded because embedded stubs are metadata-only after
// the in-process embedded transport was removed. Bundled plugins ship a real
// subprocess binary and must always shadow embedded stubs so the host boots
// the actual plugin rather than a no-op stub.
//
// The returned list is deduplicated by plugin name across all three tiers:
// at most one entry per name, and that entry is the
// highest-precedence one — exactly what the boot loader selects. Any future
// caller that iterates the list directly (e.g. CLI list commands) therefore
// sees the same set the loader does, with no duplicate-name entries.
func DiscoverAllIncludingDisabled(projectRoot string, strict ...bool) ([]DiscoveredPlugin, error) {
	return discoverAllIncludingDisabled(projectRoot, true, strict...)
}

// DiscoverAllIncludingDisabledReadOnly is DiscoverAllIncludingDisabled for a
// caller that must not write. It keeps the bundled tier's source and rank (the
// read-only materializeBundled path reads the staged bytes and never creates
// the cache), so documentation provenance is identical to the materializing
// path. Precedence and name deduplication stay here, in the single discovery
// owner.
func DiscoverAllIncludingDisabledReadOnly(projectRoot string, strict ...bool) ([]DiscoveredPlugin, error) {
	return discoverAllIncludingDisabled(projectRoot, false, strict...)
}

func discoverAllIncludingDisabled(projectRoot string, materialize bool, strict ...bool) ([]DiscoveredPlugin, error) {
	failFast := len(strict) > 0 && strict[0]

	// Step 1: disk plugins (highest precedence).
	disk, err := Discover(projectRoot, strict...)
	if err != nil {
		return nil, err
	}

	seen := make(map[string]bool, len(disk))
	result := make([]DiscoveredPlugin, 0, len(disk))
	result = appendUniqueByName(result, seen, disk)

	// Step 2: bundled binary plugins (second-highest precedence). A read-only
	// caller keeps this tier's source and rank but reads the staged bytes and
	// never materializes the cache, so bundled provenance survives without a
	// write.
	missing := make(map[string]*Manifest)
	bundled, err := materializeBundled(slog.Default(), missing, materialize)
	if err != nil {
		var isolation *TestIsolationRequiredError
		if failFast || errors.As(err, &isolation) {
			return nil, err
		}
		slog.Warn("bundled plugin discovery failed", "error", err)
	}
	result = appendUniqueByName(result, seen, bundled)

	// Step 3: embedded metadata stubs (lowest precedence).
	embedded, err := DiscoverEmbedded()
	if err != nil {
		return nil, err
	}
	for i := range embedded {
		embedded[i].missingBundledRuntime = missing[embedded[i].Manifest.Name]
	}
	result = appendUniqueByName(result, seen, embedded)

	return result, nil
}

func appendUniqueByName(result []DiscoveredPlugin, seen map[string]bool, candidates []DiscoveredPlugin) []DiscoveredPlugin {
	for _, dp := range candidates {
		if dp.Manifest == nil || seen[dp.Manifest.Name] {
			continue
		}
		seen[dp.Manifest.Name] = true
		result = append(result, dp)
	}
	return result
}

func scanPluginDir(dir string, source string, failFast bool) ([]DiscoveredPlugin, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		if failFast {
			return nil, fmt.Errorf("reading plugin directory %s: %w", dir, err)
		}
		slog.Warn("skipping plugin directory", "dir", dir, "error", err)
		return nil, nil
	}

	dirsByName := make(map[string]string)
	var result []DiscoveredPlugin
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		pluginDir := filepath.Join(dir, entry.Name())

		// Try plugin.json first (takes precedence per package-format.md).
		dp, err := tryPluginJSON(pluginDir, source, failFast)
		if err != nil {
			return nil, err // only returned when failFast
		}
		if dp == nil {
			// Fall back to plugin.yaml.
			dp, err = tryPluginYAML(pluginDir, source, failFast)
			if err != nil {
				return nil, err
			}
		}
		if dp == nil {
			continue
		}
		name := dp.Manifest.Name
		if firstDir, exists := dirsByName[name]; exists {
			return nil, fmt.Errorf("duplicate plugin name %q in %q and %q", name, firstDir, dp.Dir)
		}
		dirsByName[name] = dp.Dir
		result = append(result, *dp)
	}

	return result, nil
}

// tryPluginJSON attempts to load a plugin.json manifest from the given directory.
// Returns nil (no error) if plugin.json does not exist. When failFast is true,
// parse/validation errors are returned; otherwise they are logged and skipped.
func tryPluginJSON(pluginDir string, source string, failFast bool) (*DiscoveredPlugin, error) {
	manifestPath := filepath.Join(pluginDir, "plugin.json")
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		if failFast {
			return nil, fmt.Errorf("reading %s: %w", manifestPath, err)
		}
		slog.Warn("skipping plugin", "path", manifestPath, "error", err)
		return nil, nil
	}

	pm, err := ParsePackageManifest(data)
	if err != nil {
		if failFast {
			return nil, fmt.Errorf("invalid manifest in %s: %w", pluginDir, err)
		}
		slog.Warn("skipping plugin with invalid plugin.json", "dir", filepath.Base(pluginDir), "error", err)
		return nil, nil
	}

	absDir, err := filepath.Abs(pluginDir)
	if err != nil {
		if failFast {
			return nil, fmt.Errorf("resolving absolute path for %s: %w", filepath.Base(pluginDir), err)
		}
		slog.Warn("skipping plugin", "dir", filepath.Base(pluginDir), "error", err)
		return nil, nil
	}

	// Resolve the binary path using platform selection.
	binaryName, err := selectPlatformBinaryForOS(pm, runtime.GOOS, runtime.GOARCH)
	if err != nil {
		if failFast {
			return nil, fmt.Errorf("platform selection for %s: %w", pm.Name, err)
		}
		slog.Warn("skipping plugin: no binary for current platform",
			"plugin", pm.Name, "platform", runtime.GOOS+"/"+runtime.GOARCH, "error", err)
		return nil, nil
	}

	// Convert to internal Manifest, overriding Binary with the platform-selected path.
	m := pm.ToManifest()
	if pm.Transport == "stdio" {
		m.Binary = binaryName
	}

	// Determine effective source. Platform-specific plugin.json packages from
	// the user plugin directory are installed binary plugins, but physical
	// project-local provenance is trust-relevant: projectRoot/.weft/plugins is
	// operator-untrusted for credential forwarding and must stay SourceProject
	// even when the manifest declares platforms.
	effectiveSource := source
	if len(pm.Platforms) > 0 && source != SourceProject {
		effectiveSource = SourceInstalled
	}

	return &DiscoveredPlugin{
		Manifest:    m,
		Dir:         absDir,
		Source:      effectiveSource,
		PackageJSON: pm,
		ReadFile:    diskPluginFileReader(absDir),
	}, nil
}

// tryPluginYAML attempts to load a plugin.yaml manifest from the given directory.
// Returns nil (no error) if plugin.yaml does not exist.
func tryPluginYAML(pluginDir string, source string, failFast bool) (*DiscoveredPlugin, error) {
	manifestPath := filepath.Join(pluginDir, "plugin.yaml")
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		if failFast {
			return nil, fmt.Errorf("reading %s: %w", manifestPath, err)
		}
		slog.Warn("skipping plugin", "path", manifestPath, "error", err)
		return nil, nil
	}

	m, err := ParseManifest(data)
	if err != nil {
		if failFast {
			return nil, fmt.Errorf("invalid manifest in %s: %w", pluginDir, err)
		}
		slog.Warn("skipping plugin with invalid manifest", "dir", filepath.Base(pluginDir), "error", err)
		return nil, nil
	}

	absDir, err := filepath.Abs(pluginDir)
	if err != nil {
		if failFast {
			return nil, fmt.Errorf("resolving absolute path for %s: %w", filepath.Base(pluginDir), err)
		}
		slog.Warn("skipping plugin", "dir", filepath.Base(pluginDir), "error", err)
		return nil, nil
	}

	return &DiscoveredPlugin{
		Manifest: m,
		Dir:      absDir,
		Source:   source,
		ReadFile: diskPluginFileReader(absDir),
	}, nil
}

// diskPluginFileReader reads manifest-named files (docs, schemas, workflows)
// inside the plugin directory only. os.Root refuses absolute paths, ".."
// escapes, and symlinks that resolve outside absDir: a project-local plugin is
// operator-untrusted, and its manifest must not name an arbitrary local file
// for weft to read and serve. Materialized bundled plugins use it too, so every
// disk-backed plugin shares one boundary; the embedded loader applies the same.
func diskPluginFileReader(absDir string) func(string) ([]byte, error) {
	return func(rel string) ([]byte, error) {
		root, err := os.OpenRoot(absDir)
		if err != nil {
			return nil, err
		}
		defer func() { _ = root.Close() }()
		f, err := root.Open(rel)
		if err != nil {
			return nil, fmt.Errorf("plugin file %q: %w", rel, err)
		}
		defer func() { _ = f.Close() }()
		return io.ReadAll(f)
	}
}

func projectPluginDirectory(root string) string { return filepath.Join(root, ".weft", "plugins") }

// userPluginDirectory preserves HOME's spelling so the census can observe and
// recheck symlinks itself.
func userPluginDirectory(home string) string { return filepath.Join(home, ".weft", "plugins") }

// UserPluginDirectory resolves HOME before joining the user plugin directory.
// When HOME cannot be resolved, it uses the supplied spelling.
func UserPluginDirectory(home string) string {
	if resolved, err := filepath.EvalSymlinks(home); err == nil {
		home = resolved
	}
	return userPluginDirectory(home)
}

var errCensusDiscoveryRootUnresolved = errors.New("census discovery root unresolved")

// censusBinaryBasename validates before Base can silently repair a bad source.
func censusBinaryBasename(binary string) (string, error) {
	if binary == "" || strings.ContainsRune(binary, 0) || strings.HasSuffix(binary, string(filepath.Separator)) {
		return "", errors.New("invalid census binary basename")
	}
	binary = filepath.FromSlash(binary)
	final := binary[strings.LastIndexByte(binary, filepath.Separator)+1:]
	if final == "" || final == "." || final == ".." {
		return "", errors.New("invalid census binary basename")
	}
	return filepath.Base(binary), nil
}

func censusParentProof(root string, missing bool) (parentInfo os.FileInfo, err error) {
	parent := filepath.Dir(root)
	directory, err := os.Open(parent)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, directory.Close()) }()
	before, err := directory.Stat()
	if err != nil || !before.IsDir() {
		return nil, errors.Join(err, errCensusDiscoveryRootUnresolved)
	}
	children, err := directory.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	if missing {
		for _, child := range children {
			if child.Name() == filepath.Base(root) {
				return nil, errCensusDiscoveryRootUnresolved
			}
		}
	}
	after, err := os.Stat(parent)
	if err != nil || !os.SameFile(before, after) {
		return nil, errors.Join(err, errCensusDiscoveryRootUnresolved)
	}
	return before, nil
}

// censusDiscoveryEntries mirrors discovery's os.IsNotExist predicate, but ONLY
// at root lstat with a proven parent; a later ReadDir error is never empty.
func censusDiscoveryEntries(ctx context.Context, root string) (entries []os.DirEntry, absent bool, err error) {
	if err = ctx.Err(); err != nil {
		return nil, false, err
	}
	if !filepath.IsAbs(root) {
		return nil, false, errCensusDiscoveryRootUnresolved
	}
	before, rootErr := os.Lstat(root)
	missing := os.IsNotExist(rootErr)
	if rootErr != nil && !missing {
		return nil, false, rootErr
	}
	parentBefore, parentErr := censusParentProof(root, missing)
	if parentErr != nil {
		return nil, false, parentErr
	}
	if missing {
		if _, again := os.Lstat(root); !os.IsNotExist(again) {
			return nil, false, errors.Join(again, errCensusDiscoveryRootUnresolved)
		}
		parentAfter, proofErr := censusParentProof(root, true)
		if proofErr != nil || !os.SameFile(parentBefore, parentAfter) {
			err = errors.Join(proofErr, errCensusDiscoveryRootUnresolved)
			return nil, false, err
		}
		return nil, true, nil
	}
	target, err := os.Stat(root)
	if err != nil || !target.IsDir() {
		return nil, false, errors.Join(err, errCensusDiscoveryRootUnresolved)
	}
	entries, readErr := os.ReadDir(root)
	if readErr != nil {
		return nil, false, readErr
	}
	for _, entry := range entries {
		if _, err = entry.Info(); err != nil {
			return nil, false, err
		}
	}
	after, e := os.Lstat(root)
	current, e2 := os.Stat(root)
	parentAfter, e3 := os.Stat(filepath.Dir(root))
	if e != nil || e2 != nil || e3 != nil || !os.SameFile(parentBefore, parentAfter) || !sameExecutableSnapshot(before, after) || !sameExecutableSnapshot(target, current) {
		return nil, false, errors.Join(e, e2, e3, errCensusDiscoveryRootUnresolved)
	}
	if err = ctx.Err(); err != nil {
		return nil, false, err
	}
	return entries, false, nil
}

func censusDiskNames(ctx context.Context, root, source string) ([]string, error) {
	entries, absent, err := censusDiscoveryEntries(ctx, root)
	if err != nil || absent {
		return nil, err
	}
	before, err := os.Stat(root)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			continue
		}
		dir := filepath.Join(root, entry.Name())
		files, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		jsonFound, yamlFound := false, false
		for _, file := range files {
			if _, err = file.Info(); err != nil {
				return nil, err
			}
			jsonFound = jsonFound || file.Name() == "plugin.json"
			yamlFound = yamlFound || file.Name() == "plugin.yaml"
		}
		var dp *DiscoveredPlugin
		if jsonFound {
			dp, err = tryPluginJSON(dir, source, true)
		} else if yamlFound {
			dp, err = tryPluginYAML(dir, source, true)
		} else {
			continue
		}
		if err != nil || dp == nil {
			return nil, errors.Join(err, errors.New("enumerated census manifest unavailable"))
		}
		if dp.Manifest.Transport == "stdio" {
			base, err := censusBinaryBasename(dp.Manifest.Binary)
			if err != nil {
				return nil, err
			}
			names = append(names, base)
		}
		after, err := os.Stat(dir)
		if err != nil || !sameExecutableSnapshot(info, after) {
			return nil, errors.Join(err, errCensusDiscoveryRootUnresolved)
		}
	}
	after, err := os.Stat(root)
	if err != nil || !sameExecutableSnapshot(before, after) {
		return nil, errors.Join(err, errCensusDiscoveryRootUnresolved)
	}
	if _, _, err = censusDiscoveryEntries(ctx, root); err != nil {
		return nil, err
	}
	return names, nil
}

// censusRawStagedNames consumes the existing compiled FS/layout/parser before
// plugin-name selection. Its caller fixes the production source to bundled.FS.
func censusRawStagedNames(ctx context.Context, source fs.FS) ([]string, error) {
	entries, err := fs.ReadDir(source, bundledStagedRoot)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		info, err := entry.Info()
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			continue
		}
		raw, err := fs.ReadFile(source, path.Join(bundledStagedRoot, entry.Name(), "plugin.yaml"))
		if err != nil {
			return nil, err
		}
		manifest, err := ParseManifest(raw)
		if err != nil {
			return nil, err
		}
		if manifest.Transport != "stdio" {
			continue
		}
		base, err := censusBinaryBasename(manifest.Binary)
		if err != nil {
			return nil, err
		}
		names = append(names, base)
	}
	return names, nil
}
func censusStagedBinaryNames(ctx context.Context) ([]string, error) {
	return censusRawStagedNames(ctx, bundled.FS)
}
func censusManifestBinaryNames(ctx context.Context, projectRoot string) ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	var names []string
	for _, source := range []struct{ root, kind string }{{projectPluginDirectory(projectRoot), SourceProject}, {userPluginDirectory(home), SourceUser}} {
		found, err := censusDiskNames(ctx, source.root, source.kind)
		if err != nil {
			return nil, err
		}
		names = append(names, found...)
	}
	staged, err := censusStagedBinaryNames(ctx)
	if err != nil {
		return nil, err
	}
	names = append(names, staged...)
	embedded, err := DiscoverEmbedded()
	if err != nil {
		return nil, err
	}
	for _, dp := range embedded {
		if dp.Manifest == nil {
			return nil, errors.New("census embedded manifest unavailable")
		}
		if dp.Manifest.Transport == "stdio" {
			base, err := censusBinaryBasename(dp.Manifest.Binary)
			if err != nil {
				return nil, err
			}
			names = append(names, base)
		}
	}
	return names, ctx.Err()
}
