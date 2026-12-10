package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/worker/runtimepath"
)

const materializedMarkerName = ".weft-materialized.json"

// TestIsolationRequiredError refuses the operator-home fallback in test binaries.
// Select a private cache or runtime through runtimeenv.Run in TestMain.
type TestIsolationRequiredError struct{}

func (*TestIsolationRequiredError) Error() string {
	return "bundled_cache_test_isolation_required: set WEFT_BUNDLED_PLUGIN_CACHE or WEFT_RUNTIME_DIR to a private location; use runtimeenv.Run in TestMain"
}

var bundledCacheTesting = testing.Testing

func bundledCacheRoot() (root string, overridden bool, err error) {
	if bundledCacheTesting() && os.Getenv("WEFT_BUNDLED_PLUGIN_CACHE") == "" && os.Getenv(runtimepath.Env) == "" {
		return "", false, &TestIsolationRequiredError{}
	}

	if root := os.Getenv("WEFT_BUNDLED_PLUGIN_CACHE"); root != "" {
		absolute, err := filepath.Abs(root)
		if err != nil {
			return "", false, fmt.Errorf("resolving bundled plugin cache base %q: %w", root, err)
		}
		if filepath.Dir(absolute) == absolute {
			return "", false, fmt.Errorf("bundled plugin cache base %q must have a distinct sibling", absolute)
		}
		return absolute + runtimepath.BundledCacheGenerationSuffix, true, nil
	}
	root, err = bundledDefaultCacheRoot()
	if err != nil {
		return "", false, err
	}
	return root, false, nil
}

// BundledCacheRoot returns the validated effective cache root without creating
// it. An explicit WEFT_BUNDLED_PLUGIN_CACHE selects its v2 sibling.
func BundledCacheRoot() (string, error) {
	root, _, err := bundledCacheRoot()
	if err != nil {
		return "", err
	}
	if err := validateBundledRuntimeCache(root); err != nil {
		return "", err
	}
	return root, nil
}

func bundledDefaultCacheRoot() (string, error) {
	if os.Getenv(runtimepath.Env) != "" {
		layout, err := runtimepath.Current()
		if err != nil {
			return "", err
		}
		return layout.BundledCache(), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("determining home directory: %w", err)
	}
	return filepath.Join(home, ".weft", "cache", runtimepath.BundledCacheDirectory), nil
}

func pluginNameDir(root, name string) string {
	return filepath.Join(root, name)
}

func pluginContentVersionDir(root, name, version, shortDigest string) string {
	return filepath.Join(root, name, version+"-"+shortDigest)
}

type materializedMarker struct {
	Version       string `json:"version"`
	ContentDigest string `json:"content_digest"`
	// LastUsedAt retains its wire name; warm reads do not renew this materialization time.
	LastUsedAt time.Time         `json:"last_used_at"`
	Checksums  map[string]string `json:"checksums"`
}

func pruneRemovedPluginCaches(logger *slog.Logger, root string, keepNames map[string]bool) error {
	if err := prepareBundledRuntimeCache(root); err != nil {
		return err
	}
	if logger == nil {
		logger = slog.Default()
	}

	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("reading bundled plugin cache root for removed-plugin eviction: %w", err)
	}

	for _, entry := range entries {
		pluginName := entry.Name()
		if !entry.IsDir() || strings.HasSuffix(pluginName, bundledLockSuffix) || keepNames[pluginName] {
			continue
		}

		dir := filepath.Join(root, pluginName)
		if err := validateBundledRuntimeDestination(dir); err != nil {
			return err
		}
		held, err := TryWithBundledCacheLock(root, pluginName, func() error { return os.RemoveAll(dir) })
		if err != nil {
			logger.Warn("failed to evict removed bundled plugin cache",
				slog.String("plugin", pluginName),
				slog.String("dir", dir),
				slog.Any("error", err),
			)
			continue
		}
		if !held {
			continue
		}
		logBundledEvent(logger, "removed-plugin-cache-eviction",
			slog.String("plugin", pluginName),
			slog.String("dir", dir),
		)
	}
	return nil
}

func readMarker(versionDir string) (*materializedMarker, error) {
	marker, _, err := readMarkerSnapshot(versionDir)
	return marker, err
}

func readMarkerSnapshot(versionDir string) (*materializedMarker, []byte, error) {
	data, err := os.ReadFile(filepath.Join(versionDir, materializedMarkerName))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, nil
		}
		return nil, nil, fmt.Errorf("reading bundled plugin marker: %w", err)
	}
	var marker materializedMarker
	if err := json.Unmarshal(data, &marker); err != nil {
		// A corrupt/incomplete marker cannot verify an entry; repair it by extraction.
		return nil, data, nil
	}
	return &marker, data, nil
}

func writeMarker(versionDir string, marker *materializedMarker) error {
	if err := validateBundledRuntimeDestination(versionDir); err != nil {
		return err
	}
	data, err := json.MarshalIndent(marker, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding bundled plugin marker: %w", err)
	}

	markerPath := filepath.Join(versionDir, materializedMarkerName)
	tempFile, err := os.CreateTemp(versionDir, ".weft-materialized-*.json")
	if err != nil {
		return fmt.Errorf("creating bundled plugin marker temp file: %w", err)
	}
	tempPath := tempFile.Name()
	removeTemp := true
	defer func() {
		if removeTemp {
			_ = os.Remove(tempPath)
		}
	}()

	if _, err := tempFile.Write(data); err != nil {
		_ = tempFile.Close()
		return fmt.Errorf("writing bundled plugin marker: %w", err)
	}
	if err := tempFile.Chmod(0o644); err != nil {
		_ = tempFile.Close()
		return fmt.Errorf("chmod bundled plugin marker: %w", err)
	}
	if err := tempFile.Close(); err != nil {
		return fmt.Errorf("closing bundled plugin marker: %w", err)
	}
	if err := os.Rename(tempPath, markerPath); err != nil {
		return fmt.Errorf("renaming bundled plugin marker: %w", err)
	}
	removeTemp = false
	return nil
}
