package plugin

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultRegistryURL is the default remote plugin registry URL.
	DefaultRegistryURL = "https://registry.wefthq.dev/v1/index.json"

	// MaxSupportedRegistryMajor is the newest registry format major this client supports.
	MaxSupportedRegistryMajor = 1

	// registryTimeout is the HTTP timeout for registry operations.
	registryTimeout = 30 * time.Second

	// maxIndexSize limits the registry index to 10MB.
	maxIndexSize = 10 * 1024 * 1024

	// maxArchiveSize limits plugin archives to 50MB.
	maxArchiveSize = 50 * 1024 * 1024

	// maxExtractedSize limits total extracted bytes to 1GB (decompression bomb defense).
	maxExtractedSize int64 = 1024 * 1024 * 1024

	// maxArchiveEntries limits the number of entries in an archive.
	maxArchiveEntries = 10000
)

// RegistryEntry describes a plugin available in the remote registry.
type RegistryEntry struct {
	Name        string                      `json:"name"`
	Version     string                      `json:"version"`
	Description string                      `json:"description,omitempty"`
	Author      string                      `json:"author,omitempty"`
	License     string                      `json:"license,omitempty"`
	Homepage    string                      `json:"homepage,omitempty"`
	Platforms   map[string]PlatformDownload `json:"platforms,omitempty"`
	SourceURL   *string                     `json:"source_url,omitempty"`
}

// PlatformDownload identifies a platform-specific plugin archive.
type PlatformDownload struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
}

// RegistryIndex is the top-level structure of the registry index.
type RegistryIndex struct {
	RegistryVersion string          `json:"registry_version"`
	Plugins         []RegistryEntry `json:"plugins"`
}

// ResolveArtifact returns the download URL + SHA-256 for the given platform,
// implementing the Platform Matching algorithm in specs/plugin/registry-protocol.md.
func (e *RegistryEntry) ResolveArtifact(goos, goarch string) (PlatformDownload, error) {
	key := goos + "/" + goarch
	if artifact, ok := e.Platforms[key]; ok && artifact.URL != "" && artifact.SHA256 != "" {
		return artifact, nil
	}

	available := make([]string, 0, len(e.Platforms))
	for platform := range e.Platforms {
		available = append(available, platform)
	}
	sort.Strings(available)

	message := fmt.Sprintf("plugin %q has no binary for %s (available: %s)", e.Name, key, strings.Join(available, ", "))
	if e.SourceURL != nil && *e.SourceURL != "" {
		message += "; a source archive is available"
	}
	return PlatformDownload{}, fmt.Errorf("%s", message)
}

// SourceFallbackURL returns the source archive URL when the entry has no usable
// binary artifact for the given platform but carries a non-empty source_url.
// Returns ("", false) when a binary is available for the platform (prefer it) or
// when no source_url is present.
func (e *RegistryEntry) SourceFallbackURL(goos, goarch string) (string, bool) {
	key := goos + "/" + goarch
	if artifact, ok := e.Platforms[key]; ok && artifact.URL != "" && artifact.SHA256 != "" {
		return "", false
	}
	if e.SourceURL != nil && *e.SourceURL != "" {
		return *e.SourceURL, true
	}
	return "", false
}

// RegistryClient fetches plugin metadata and archives from a remote registry.
type RegistryClient struct {
	URL    string
	client *http.Client
}

// NewRegistryClient creates a registry client for the given URL.
// If url is empty, DefaultRegistryURL is used.
func NewRegistryClient(url string) *RegistryClient {
	if url == "" {
		url = DefaultRegistryURL
	}
	return &RegistryClient{
		URL: url,
		client: &http.Client{
			Timeout: registryTimeout,
		},
	}
}

// FetchIndex retrieves and parses the registry index.
func (rc *RegistryClient) FetchIndex() (*RegistryIndex, error) {
	resp, err := rc.client.Get(rc.URL)
	if err != nil {
		return nil, fmt.Errorf("fetching registry index: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("registry returned status %d", resp.StatusCode)
	}

	data, err := readIndexCapped(resp.Body, maxIndexSize)
	if err != nil {
		return nil, fmt.Errorf("reading registry index: %w", err)
	}

	var index RegistryIndex
	if err := json.Unmarshal(data, &index); err != nil {
		return nil, fmt.Errorf("parsing registry index: %w", err)
	}
	if index.RegistryVersion != "" {
		major, err := registryMajor(index.RegistryVersion)
		if err != nil || major > MaxSupportedRegistryMajor {
			return nil, fmt.Errorf("unsupported registry format version %q: upgrade weft", index.RegistryVersion)
		}
	}

	return &index, nil
}

func registryMajor(version string) (int, error) {
	majorText := version
	if dot := strings.IndexByte(version, '.'); dot >= 0 {
		majorText = version[:dot]
	}
	return strconv.Atoi(majorText)
}

// readIndexCapped reads r fully into memory, failing closed with an explicit
// exceeds-maximum-size error if r yields more than maxSize bytes instead of
// silently truncating at the cap the way io.LimitReader does. It reads one byte
// past the cap so an input sized exactly at the cap is detectable as an overflow.
// Split out with an explicit cap (like extractTarGzLimited) so truncation
// detection is testable without a multi-megabyte payload.
func readIndexCapped(r io.Reader, maxSize int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxSize+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxSize {
		return nil, fmt.Errorf("registry index exceeds maximum size (%d bytes)", maxSize)
	}
	return data, nil
}

// downloadCapped streams src into dst while computing its SHA-256, failing closed
// with an explicit exceeds-maximum-size error if src yields more than maxSize
// bytes instead of silently truncating. It reads one byte past the cap so an
// input sized exactly at the cap is detectable as an overflow. Returns the bytes
// written and the SHA-256 hex digest. The explicit cap (like extractTarGzLimited)
// makes truncation detection testable without a multi-megabyte payload.
func downloadCapped(dst io.Writer, src io.Reader, maxSize int64) (int64, string, error) {
	hasher := sha256.New()
	written, err := io.Copy(dst, io.TeeReader(io.LimitReader(src, maxSize+1), hasher))
	if err != nil {
		return written, "", err
	}
	if written > maxSize {
		return written, "", fmt.Errorf("archive exceeds maximum size (%d bytes)", maxSize)
	}
	return written, hex.EncodeToString(hasher.Sum(nil)), nil
}

// DownloadSourceArchive downloads the source tar.gz at srcURL, enforces the
// archive size cap, computes its SHA-256, and extracts it into a fresh temporary
// directory under parentDir. The caller owns cleanup of a successfully returned
// extraction directory.
func DownloadSourceArchive(srcURL, parentDir string, httpClient *http.Client) (extractDir, sha256hex string, err error) {
	parsedURL, err := url.Parse(srcURL)
	if err != nil || parsedURL.Scheme != "https" {
		return "", "", fmt.Errorf("source archive URL must use https, got %q", srcURL)
	}

	if parentDir == "" {
		parentDir = os.TempDir()
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: registryTimeout}
	}

	resp, err := httpClient.Get(srcURL)
	if err != nil {
		return "", "", fmt.Errorf("downloading source archive: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("source archive download returned status %d", resp.StatusCode)
	}

	tmpFile, err := os.CreateTemp(parentDir, ".weft-src-*.tar.gz")
	if err != nil {
		return "", "", fmt.Errorf("creating source archive temp file: %w", err)
	}
	tmpPath := tmpFile.Name()
	defer func() { _ = os.Remove(tmpPath) }()

	written, digest, err := downloadCapped(tmpFile, resp.Body, maxArchiveSize)
	if err != nil {
		_ = tmpFile.Close()
		return "", "", fmt.Errorf("writing source archive: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return "", "", fmt.Errorf("closing source archive temp file: %w", err)
	}
	if written == 0 {
		return "", "", fmt.Errorf("downloaded source archive is empty")
	}

	extractDir, err = os.MkdirTemp(parentDir, ".weft-src-*")
	if err != nil {
		return "", "", fmt.Errorf("creating source extract directory: %w", err)
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(extractDir)
			extractDir = ""
		}
	}()

	if err = extractTarGz(tmpPath, extractDir); err != nil {
		return extractDir, digest, fmt.Errorf("extracting source archive: %w", err)
	}
	return extractDir, digest, nil
}

// Lookup finds an entry by name in the index. Returns nil if not found.
func (idx *RegistryIndex) Lookup(name string) *RegistryEntry {
	for i := range idx.Plugins {
		if idx.Plugins[i].Name == name {
			return &idx.Plugins[i]
		}
	}
	return nil
}

// LookupVersion finds an entry by name and version. Returns nil if not found.
func (idx *RegistryIndex) LookupVersion(name, version string) *RegistryEntry {
	for i := range idx.Plugins {
		if idx.Plugins[i].Name == name && idx.Plugins[i].Version == version {
			return &idx.Plugins[i]
		}
	}
	return nil
}

// ParseNameVersion splits a "name@version" string into name and version parts.
// If no "@" is present, version is empty.
func ParseNameVersion(s string) (name, version string) {
	if idx := strings.LastIndex(s, "@"); idx > 0 {
		return s[:idx], s[idx+1:]
	}
	return s, ""
}

// pluginArchiveFile is the temp file a downloaded plugin archive is streamed
// into. It is an interface so tests can inject a failing Close.
type pluginArchiveFile interface {
	io.Writer
	Name() string
	Close() error
}

// createPluginArchiveTempFile creates the temp file for a downloaded plugin
// archive. It is a package-level seam so tests can substitute a wrapper whose
// Close fails.
var createPluginArchiveTempFile = func(dir, pattern string) (pluginArchiveFile, error) {
	return os.CreateTemp(dir, pattern)
}

// Install downloads a plugin from the registry and installs it to destDir.
// The archive is a tar.gz containing the plugin directory structure.
// The checksum is verified against the entry's SHA-256 hex digest.
func Install(entry *RegistryEntry, destDir string, httpClient *http.Client) error {
	if entry == nil {
		return fmt.Errorf("registry entry is nil")
	}

	// Validate name to prevent path traversal (same rules as Uninstall).
	if strings.Contains(entry.Name, "/") || strings.Contains(entry.Name, string(os.PathSeparator)) || strings.Contains(entry.Name, "..") {
		return fmt.Errorf("invalid plugin name %q", entry.Name)
	}
	if filepath.IsAbs(entry.Name) {
		return fmt.Errorf("invalid plugin name %q", entry.Name)
	}
	// Verify the resolved plugin directory stays within destDir.
	cleanDest := filepath.Clean(destDir)
	cleanPlugin := filepath.Clean(filepath.Join(destDir, entry.Name))
	if !strings.HasPrefix(cleanPlugin, cleanDest+string(os.PathSeparator)) {
		return fmt.Errorf("invalid plugin name %q: resolves outside destination", entry.Name)
	}

	artifact, err := entry.ResolveArtifact(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return err
	}

	if httpClient == nil {
		httpClient = &http.Client{Timeout: registryTimeout}
	}

	// Download archive to a temporary file.
	resp, err := httpClient.Get(artifact.URL)
	if err != nil {
		return fmt.Errorf("downloading plugin %q: %w", entry.Name, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download of plugin %q returned status %d", entry.Name, resp.StatusCode)
	}

	tmpFile, err := createPluginArchiveTempFile("", "weft-plugin-*.tar.gz")
	if err != nil {
		return fmt.Errorf("creating temp file: %w", err)
	}
	tmpPath := tmpFile.Name()
	defer os.Remove(tmpPath)

	written, gotChecksum, err := downloadCapped(tmpFile, resp.Body, maxArchiveSize)
	if err != nil {
		if closeErr := tmpFile.Close(); closeErr != nil {
			return fmt.Errorf("writing archive for plugin %q: %w (closing temp file: %v)", entry.Name, err, closeErr)
		}
		return fmt.Errorf("writing archive for plugin %q: %w", entry.Name, err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("closing archive for plugin %q: %w", entry.Name, err)
	}

	if written == 0 {
		return fmt.Errorf("downloaded archive for plugin %q is empty", entry.Name)
	}

	// Verify checksum.
	if gotChecksum != artifact.SHA256 {
		return fmt.Errorf("checksum mismatch for plugin %q: got %s, want %s", entry.Name, gotChecksum, artifact.SHA256)
	}

	// Create parent directory.
	pluginDir := filepath.Join(destDir, entry.Name)
	if err := os.MkdirAll(filepath.Dir(pluginDir), 0o755); err != nil {
		return fmt.Errorf("creating plugins directory: %w", err)
	}

	// Extract to temp directory first for atomicity.
	tmpExtract, err := os.MkdirTemp(filepath.Dir(pluginDir), ".install-*")
	if err != nil {
		return fmt.Errorf("creating temp extract directory: %w", err)
	}
	defer os.RemoveAll(tmpExtract)

	if err := extractTarGz(tmpPath, tmpExtract); err != nil {
		return fmt.Errorf("extracting plugin %q: %w", entry.Name, err)
	}

	// Verify the extracted plugin has a valid manifest (plugin.json or plugin.yaml).
	// Archives may contain files at root or inside a subdirectory named after the plugin.
	manifestData, manifestPath, err := findManifest(tmpExtract, entry.Name)
	if err != nil {
		return fmt.Errorf("plugin %q archive missing plugin.json or plugin.yaml: %w", entry.Name, err)
	}
	if strings.HasSuffix(manifestPath, ".json") {
		if _, err := ParsePackageManifest(manifestData); err != nil {
			return fmt.Errorf("plugin %q has invalid manifest: %w", entry.Name, err)
		}
	} else {
		if _, err := ParseManifest(manifestData); err != nil {
			return fmt.Errorf("plugin %q has invalid manifest: %w", entry.Name, err)
		}
	}

	if err := AtomicReplaceDir(tmpExtract, pluginDir); err != nil {
		return fmt.Errorf("installing plugin %q: %w", entry.Name, err)
	}

	return nil
}

// findManifest searches for plugin.json or plugin.yaml in the extracted directory.
// Checks both the root and a subdirectory named after the plugin (archives may
// use either structure).
func findManifest(extractDir, pluginName string) (data []byte, path string, err error) {
	candidates := []string{
		filepath.Join(extractDir, "plugin.json"),
		filepath.Join(extractDir, "plugin.yaml"),
		filepath.Join(extractDir, pluginName, "plugin.json"),
		filepath.Join(extractDir, pluginName, "plugin.yaml"),
	}
	for _, path := range candidates {
		data, err := os.ReadFile(path)
		if err == nil {
			return data, path, nil
		}
	}
	return nil, "", fmt.Errorf("no plugin.json or plugin.yaml found in %q or %q", extractDir, filepath.Join(extractDir, pluginName))
}

// Uninstall removes an installed plugin by name from the given plugins directory.
func Uninstall(name string, pluginsDir string) error {
	if name == "" {
		return fmt.Errorf("plugin name is required")
	}

	// Validate name to prevent path traversal.
	if name == "." || name == ".." {
		return fmt.Errorf("invalid plugin name %q", name)
	}
	if strings.Contains(name, "/") || strings.Contains(name, string(os.PathSeparator)) || strings.Contains(name, "..") {
		return fmt.Errorf("invalid plugin name %q", name)
	}

	pluginDir := filepath.Join(pluginsDir, name)
	info, err := os.Stat(pluginDir)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("plugin %q is not installed in %s", name, pluginsDir)
		}
		return fmt.Errorf("checking plugin %q: %w", name, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("plugin %q path is not a directory", name)
	}

	if err := os.RemoveAll(pluginDir); err != nil {
		return fmt.Errorf("removing plugin %q: %w", name, err)
	}

	return nil
}

// extractTarGz extracts a tar.gz archive to the given directory using the
// package-level decompression-bomb caps. When every entry shares a single
// common top-level directory, that directory is stripped like
// tar --strip-components=1. Entries exceeding the per-file cap are rejected
// instead of truncated.
func extractTarGz(archivePath, destDir string) error {
	return extractTarGzLimited(archivePath, destDir, maxExtractedSize, maxArchiveSize, maxArchiveEntries)
}

func sanitizeTarName(hdr *tar.Header) (string, error) {
	clean := filepath.Clean(hdr.Name)
	if strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
		return "", fmt.Errorf("illegal path in archive: %s", hdr.Name)
	}
	return clean, nil
}

func computeStripRoot(archivePath string, maxTotalBytes, maxFileSize int64, maxEntries int) (string, error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()

	gzr, err := gzip.NewReader(f)
	if err != nil {
		return "", fmt.Errorf("creating gzip reader: %w", err)
	}
	defer func() { _ = gzr.Close() }()

	tr := tar.NewReader(gzr)
	var total int64
	entryCount := 0
	root := ""
	haveRoot := false
	hasChild := false
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", fmt.Errorf("reading tar entry: %w", err)
		}

		entryCount++
		if entryCount > maxEntries {
			return "", fmt.Errorf("archive exceeds maximum entry count (%d)", maxEntries)
		}

		clean, err := sanitizeTarName(hdr)
		if err != nil {
			return "", err
		}
		if clean == "." {
			continue
		}

		if hdr.Size < 0 || hdr.Size > maxFileSize {
			return "", fmt.Errorf("archive entry %s exceeds maximum file size (%d bytes)", hdr.Name, maxFileSize)
		}
		total += hdr.Size
		if total > maxTotalBytes {
			return "", fmt.Errorf("archive exceeds maximum extracted size (%d bytes)", maxTotalBytes)
		}

		slash := filepath.ToSlash(clean)
		seg := slash
		if idx := strings.Index(slash, "/"); idx >= 0 {
			seg = slash[:idx]
		}
		if !haveRoot {
			root = seg
			haveRoot = true
		} else if seg != root {
			return "", nil
		}
		if slash != seg {
			hasChild = true
		}
	}

	if !haveRoot || !hasChild {
		return "", nil
	}
	return root, nil
}

// extractTarGzLimited is the cap-parameterized core of extractTarGz. Production
// callers use extractTarGz (which supplies the package consts); the explicit
// limits, including maxFileSize for an individual entry, make the
// decompression-bomb defenses deterministically testable without fabricating a
// gigabyte-scale archive.
func extractTarGzLimited(archivePath, destDir string, maxTotalBytes, maxFileSize int64, maxEntries int) error {
	stripRoot, err := computeStripRoot(archivePath, maxTotalBytes, maxFileSize, maxEntries)
	if err != nil {
		return err
	}

	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()

	gzr, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("creating gzip reader: %w", err)
	}
	defer gzr.Close()

	tr := tar.NewReader(gzr)
	var totalExtracted int64
	entryCount := 0
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("reading tar entry: %w", err)
		}

		entryCount++
		if entryCount > maxEntries {
			return fmt.Errorf("archive exceeds maximum entry count (%d)", maxEntries)
		}

		cleanName, err := sanitizeTarName(hdr)
		if err != nil {
			return err
		}

		rel := cleanName
		if stripRoot != "" {
			slash := filepath.ToSlash(cleanName)
			if slash == stripRoot {
				continue
			}
			if strings.HasPrefix(slash, stripRoot+"/") {
				rel = filepath.FromSlash(strings.TrimPrefix(slash, stripRoot+"/"))
			}
		}

		target := filepath.Join(destDir, rel)

		// Ensure the target is within destDir.
		if !strings.HasPrefix(target, filepath.Clean(destDir)+string(os.PathSeparator)) && target != filepath.Clean(destDir) {
			return fmt.Errorf("illegal path in archive: %s", hdr.Name)
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if hdr.Size < 0 || hdr.Size > maxFileSize {
				return fmt.Errorf("archive entry %s exceeds maximum file size (%d bytes)", hdr.Name, maxFileSize)
			}
			totalExtracted += hdr.Size
			if totalExtracted > maxTotalBytes {
				return fmt.Errorf("archive exceeds maximum extracted size (%d bytes)", maxTotalBytes)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			outFile, err := os.OpenFile(target, os.O_RDWR|os.O_CREATE|os.O_TRUNC, os.FileMode(hdr.Mode)&0o755|0o644)
			if err != nil {
				return err
			}
			written, copyErr := io.CopyN(outFile, tr, hdr.Size)
			closeErr := outFile.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
			if written != hdr.Size {
				return io.ErrUnexpectedEOF
			}
		case tar.TypeSymlink:
			linkname := hdr.Linkname
			if filepath.IsAbs(linkname) {
				return fmt.Errorf("illegal symlink target in archive: %s -> %s", hdr.Name, linkname)
			}
			resolved := filepath.Clean(filepath.Join(filepath.Dir(target), linkname))
			cleanDest := filepath.Clean(destDir)
			if !strings.HasPrefix(resolved, cleanDest+string(os.PathSeparator)) && resolved != cleanDest {
				return fmt.Errorf("illegal symlink target in archive: %s -> %s", hdr.Name, linkname)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := os.Symlink(linkname, target); err != nil {
				return err
			}
		}
	}

	return nil
}
