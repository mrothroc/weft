package plugin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// ExecutableInventory is a read-only binary identity observation. It does not
// discover/activate plugins, materialize a cache, or grant execution authority.
type ExecutableInventory struct {
	digests     map[string]bool
	hostPath    string
	hostImage   os.FileInfo
	images      []os.FileInfo
	cacheRoot   string
	binaryNames []string
}

// ObserveExecutableInventory binds the captured host executable and retained
// materializer entries. Inputs come from the host and cache owners, not the wire.
// Missing caches are empty; partial or corrupt retained entries refuse.
func ObserveExecutableInventory(ctx context.Context, hostPath, cacheRoot string) (*ExecutableInventory, error) {
	if !filepath.IsAbs(hostPath) || !filepath.IsAbs(cacheRoot) {
		return nil, errors.New("absolute executable inventory paths required")
	}
	var hostImage os.FileInfo
	host, err := stableExecutableSnapshot(ctx, hostPath, func(info os.FileInfo) { hostImage = info })
	if err != nil {
		return nil, err
	}
	out := &ExecutableInventory{digests: map[string]bool{host: true}, hostPath: hostPath, hostImage: hostImage, images: []os.FileInfo{hostImage}, cacheRoot: cacheRoot}
	names, err := os.ReadDir(cacheRoot)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		if name.Type()&os.ModeSymlink != 0 {
			return nil, errors.New("executable cache alias is unverifiable")
		}
		if !name.IsDir() {
			continue
		}
		// An active materialization has no stable inventory yet.
		if strings.HasSuffix(name.Name(), ".lock") {
			return nil, errors.New("executable cache materialization in progress")
		}
		versions, e := os.ReadDir(filepath.Join(cacheRoot, name.Name()))
		if e != nil {
			return nil, e
		}
		for _, version := range versions {
			if version.Type()&os.ModeSymlink != 0 {
				return nil, errors.New("executable entry alias is unverifiable")
			}
			if !version.IsDir() {
				continue
			}
			entry := filepath.Join(cacheRoot, name.Name(), version.Name())
			var image os.FileInfo
			actual, binaryName, e := cacheEntryExecutableSnapshot(ctx, entry, name.Name(), func(info os.FileInfo) { image = info })
			if e != nil {
				return nil, e
			}
			if actual == "" {
				continue
			}

			out.binaryNames = append(out.binaryNames, binaryName)
			out.digests[actual] = true
			out.images = append(out.images, image)
		}
	}
	return out, nil
}

// Matches reads the candidate image through one descriptor. Copies with another
// name or inode still match by content; names and argv are never evidence.
func (i *ExecutableInventory) Matches(ctx context.Context, path string) (bool, error) {
	return i.matches(ctx, path, stableExecutableDigest)
}

func (i *ExecutableInventory) matches(ctx context.Context, path string, digestImage func(context.Context, string) (string, error)) (bool, error) {
	if i == nil || len(i.digests) == 0 {
		return false, errors.New("executable inventory unavailable")
	}
	if err := i.validateHostImage(ctx); err != nil {
		return false, err
	}
	image, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	for _, known := range i.images {
		if sameExecutableSnapshot(known, image) {
			return true, nil
		}
	}
	digest, err := digestImage(ctx, path)
	if err != nil || i.digests[digest] {
		return i.digests[digest], err
	}
	// Consult the materializer's own marker beside this native candidate, so
	// another runtime root is not hidden by the coordinator's cache location.
	// This reads ancestors of one observed executable; it discovers no journals.
	for entry := filepath.Dir(path); ; entry = filepath.Dir(entry) {
		marker, e := readMarker(entry)
		if e != nil {
			return false, e
		}
		if marker != nil {
			actual, e := cacheEntryExecutable(ctx, entry, "")
			return actual != "" && actual == digest, e
		}
		if filepath.Dir(entry) == entry {
			break
		}
	}
	return false, nil

}

// cacheEntryExecutable reuses the materializer's marker framing and binary
// selection, verifying the manifest and actual image before trusting a digest.
func cacheEntryExecutable(ctx context.Context, entry, expectedName string) (string, error) {
	digest, _, err := cacheEntryExecutableSnapshot(ctx, entry, expectedName, nil)
	return digest, err
}
func cacheEntryExecutableSnapshot(ctx context.Context, entry, expectedName string, observe func(os.FileInfo)) (string, string, error) {
	marker, err := readMarker(entry)
	if err != nil || marker == nil {
		return "", "", errors.Join(err, errors.New("executable cache marker unavailable"))
	}
	raw, err := os.ReadFile(filepath.Join(entry, "plugin.yaml"))
	if err != nil {
		return "", "", err
	}
	manifest, err := ParseManifest(raw)
	if err != nil {
		return "", "", err
	}
	if expectedName != "" && manifest.Name != expectedName {
		return "", "", errors.New("executable cache manifest identity mismatch")
	}
	digest, err := BundledChecksumDigest(manifest.Name, marker.Checksums)
	if err != nil || digest != marker.ContentDigest {
		return "", "", errors.New("executable cache marker identity mismatch")
	}
	manifestDigest, err := checksumFile(bytes.NewReader(raw))
	if err != nil || marker.Checksums[filepath.ToSlash(filepath.Join(bundledStagedRoot, manifest.Name, "plugin.yaml"))] != manifestDigest {
		return "", "", errors.New("executable manifest checksum mismatch")
	}
	binary, hasBinary, err := bundledRuntimeBinaryFSPath(manifest.Name, manifest)
	if err != nil {
		return "", "", err
	}
	if !hasBinary {
		return "", "", nil
	}
	want := marker.Checksums[binary]
	if want == "" {
		return "", "", errors.New("executable cache binary checksum missing")
	}
	actual, err := stableExecutableSnapshot(ctx, filepath.Join(entry, filepath.FromSlash(manifest.Binary)), observe)
	if err != nil || actual != want {
		return "", "", errors.Join(err, errors.New("executable cache binary changed"))
	}
	base, err := censusBinaryBasename(manifest.Binary)
	if err != nil {
		return "", "", err
	}
	return actual, base, nil
}

func checksumFile(reader io.Reader) (string, error) {
	hasher := sha256.New()
	if _, err := io.Copy(hasher, reader); err != nil {
		return "", err
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

type executableReader struct {
	context.Context
	io.Reader
}

func (r executableReader) Read(p []byte) (int, error) {
	if err := r.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}
func stableExecutableDigest(ctx context.Context, path string) (string, error) {
	return stableExecutableSnapshot(ctx, path, nil)
}
func stableExecutableSnapshot(ctx context.Context, path string, observe func(os.FileInfo)) (digest string, err error) {
	if !filepath.IsAbs(path) {
		return "", errors.New("absolute executable required")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(filepath.Dir(resolved))
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	leaf := filepath.Base(resolved)
	file, err := openExecutableImage(root, leaf)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	before, err := file.Stat()
	if err != nil || !before.Mode().IsRegular() {
		return "", errors.Join(err, errors.New("executable is not a regular file"))
	}
	digest, err = checksumFile(executableReader{ctx, file})
	if err != nil {
		return "", err
	}
	after, e := file.Stat()
	current, e2 := root.Stat(leaf)
	if e != nil || e2 != nil || !os.SameFile(before, after) || !os.SameFile(after, current) || before.Size() != after.Size() || before.Mode() != after.Mode() || !before.ModTime().Equal(after.ModTime()) || current.Size() != after.Size() || !current.ModTime().Equal(after.ModTime()) {
		return "", fmt.Errorf("executable identity changed: %w", errors.Join(e, e2, errors.New("incoherent image")))
	}
	if observe != nil {
		observe(after)
	}
	if err = ctx.Err(); err != nil {
		return "", err
	}
	return digest, nil
}

// A changed installed reference is unknown evidence, never a reason to classify
// a newly installed image as foreign using an older inventory's digest set.
func (i *ExecutableInventory) validateHostImage(ctx context.Context) (err error) {
	if err = ctx.Err(); err != nil {
		return err
	}
	if i.hostImage == nil {
		return errors.New("host executable reference unavailable")
	}
	resolved, err := filepath.EvalSymlinks(i.hostPath)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(filepath.Dir(resolved))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	current, err := root.Stat(filepath.Base(resolved))
	if err != nil {
		return err
	}
	if !os.SameFile(current, i.hostImage) || current.Size() != i.hostImage.Size() || current.Mode() != i.hostImage.Mode() || !current.ModTime().Equal(i.hostImage.ModTime()) {
		return errors.New("host executable reference changed")
	}
	return nil
}

// CensusMatcher scopes memoized evidence to one independent census. Every lookup
// validates the installed reference and the current candidate metadata first.
func (i *ExecutableInventory) CensusMatcher() func(context.Context, string) (bool, error) {
	return i.censusMatcher(i.Matches)
}

func (i *ExecutableInventory) censusMatcher(match func(context.Context, string) (bool, error)) func(context.Context, string) (bool, error) {
	type evidence struct {
		image os.FileInfo
		known bool
	}
	var retained []evidence
	positivePaths := map[string]bool{}
	return func(ctx context.Context, path string) (bool, error) {
		if err := i.validateHostImage(ctx); err != nil {
			return positivePaths[path], err
		}
		before, err := os.Stat(path)
		if err != nil {
			return positivePaths[path], censusCandidateError(path, err)
		}
		for _, prior := range retained {
			if sameExecutableSnapshot(prior.image, before) {
				if prior.known {
					positivePaths[path] = true
				}
				if positivePaths[path] && !prior.known {
					return true, errors.New("previous positive executable replaced")
				}
				return prior.known, nil
			}
		}
		known, err := match(ctx, path)
		if known {
			positivePaths[path] = true
		}
		if err != nil {
			return known || positivePaths[path], err
		}
		after, err := os.Stat(path)
		if err != nil {
			return known || positivePaths[path], censusCandidateError(path, err)
		}
		if !sameExecutableSnapshot(before, after) {
			return known || positivePaths[path], errors.New("executable changed during census classification")
		}
		if positivePaths[path] && !known {
			return true, errors.New("previous positive executable replaced")
		}
		retained = append(retained, evidence{after, known})
		return known, nil
	}
}

type censusMissingExecutable struct {
	path string
	err  error
}

func (e *censusMissingExecutable) Error() string                   { return e.err.Error() }
func (e *censusMissingExecutable) Unwrap() error                   { return e.err }
func (e *censusMissingExecutable) MissingCensusExecutable() string { return e.path }
func censusCandidateError(path string, err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return &censusMissingExecutable{path, err}
	}
	return err
}

func sameExecutableSnapshot(a, b os.FileInfo) bool {
	// Change time prevents stale negative evidence after an in-place rewrite
	// that restores mtime. Atime is deliberately excluded: hashing reads the file.
	return a != nil && b != nil && a.Sys() != nil && b.Sys() != nil && os.SameFile(a, b) && a.Mode() == b.Mode() && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime()) && sameExecutableChangeTime(a, b)
}

var errCensusHostNameMissing = errors.New("captured host basename missing")
var errCensusLocationUnresolved = errors.New("census location unresolved")

// CensusBinaryNames freezes refusal-only basenames. A hit or miss grants no identity.
func (i *ExecutableInventory) CensusBinaryNames(ctx context.Context, projectRoot string) ([]string, error) {
	if i == nil {
		return nil, errCensusHostNameMissing
	}
	if err := i.validateHostImage(ctx); err != nil {
		return nil, err
	}
	hostBase, err := censusBinaryBasename(i.hostPath)
	if err != nil {
		return nil, err
	}
	names, err := censusManifestBinaryNames(ctx, projectRoot)
	if err != nil {
		return nil, err
	}
	names = append(names, i.binaryNames...)
	names = append(names, hostBase)
	sort.Strings(names)
	names = slices.Compact(names)
	if len(names) == 0 || !slices.Contains(names, hostBase) {
		return nil, errCensusHostNameMissing
	}
	for _, name := range names {
		if base, e := censusBinaryBasename(name); e != nil || base != name {
			return nil, errCensusHostNameMissing
		}
	}
	return slices.Clone(names), nil
}

type censusLocationRoot struct {
	lexical, resolved string
	info              os.FileInfo
	absent            bool
}

// censusResolveLocation follows symlinks BEFORE consuming subsequent dot-dot.
// Missing tails are permitted only without later dot-dot traversal.
func censusResolveLocation(raw string) (string, string, error) {
	if !filepath.IsAbs(raw) {
		return "", "", errCensusLocationUnresolved
	}
	parts := strings.Split(raw, string(filepath.Separator))
	current := string(filepath.Separator)
	prefix := current
	links := 0
	for len(parts) > 0 {
		component := parts[0]
		parts = parts[1:]
		if component == "" || component == "." {
			continue
		}
		if component == ".." {
			current = filepath.Dir(current)
			prefix = current
			continue
		}
		next := filepath.Join(current, component)
		info, err := os.Lstat(next)
		if os.IsNotExist(err) {
			for _, tail := range parts {
				if tail == ".." {
					return "", "", errCensusLocationUnresolved
				}
			}
			return filepath.Join(append([]string{next}, parts...)...), prefix, nil
		}
		if err != nil {
			return "", "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			links++
			if links > 40 {
				return "", "", errCensusLocationUnresolved
			}
			target, err := os.Readlink(next)
			if err != nil {
				return "", "", err
			}
			if filepath.IsAbs(target) {
				current = string(filepath.Separator)
			}
			parts = append(strings.Split(target, string(filepath.Separator)), parts...)
			continue
		}
		if len(parts) > 0 && !info.IsDir() {
			return "", "", errCensusLocationUnresolved
		}
		current = next
		prefix = current
	}
	return current, prefix, nil
}
func censusComponentContains(root, candidate string) bool {
	rel, err := filepath.Rel(root, candidate)
	return err == nil && (rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))))
}
func censusRootLocation(ctx context.Context, root string, discovery bool) (censusLocationRoot, error) {
	out := censusLocationRoot{lexical: root}
	if discovery {
		_, absent, err := censusDiscoveryEntries(ctx, root)
		if err != nil {
			return out, err
		}
		out.absent = absent
	}
	resolved, _, err := censusResolveLocation(root)
	if err != nil {
		return out, err
	}
	out.resolved = resolved
	info, err := os.Stat(root)
	if err != nil {
		if out.absent || os.IsNotExist(err) && !discovery {
			out.absent = true
			return out, nil
		}
		return out, err
	}
	if !info.IsDir() {
		return out, errCensusLocationUnresolved
	}
	out.info = info
	return out, nil
}
func (r censusLocationRoot) contains(raw, resolved, prefix string) (bool, error) {
	// raw has already been traversed safely; lexical evidence may only add denial.
	lexicalHit := !strings.Contains(raw, string(filepath.Separator)+"..") && censusComponentContains(r.lexical, raw)
	if lexicalHit {
		return true, nil
	}
	resolvedHit := censusComponentContains(r.resolved, resolved)
	if resolvedHit {
		return true, nil
	}
	identityHit := false
	if r.info != nil {
		for candidate := prefix; ; candidate = filepath.Dir(candidate) {
			info, err := os.Stat(candidate)
			if err != nil {
				return false, err
			}
			if os.SameFile(r.info, info) {
				identityHit = true
				break
			}
			if filepath.Dir(candidate) == candidate {
				break
			}
		}
	}
	if identityHit {
		return true, nil
	}
	if r.absent {
		parent, err := os.Stat(filepath.Dir(r.resolved))
		if err != nil {
			return false, err
		}
		observed, err := os.Stat(prefix)
		if err != nil {
			return false, err
		}
		if os.SameFile(parent, observed) {
			rel, err := filepath.Rel(prefix, resolved)
			if err != nil {
				return false, err
			}
			first := strings.Split(rel, string(filepath.Separator))[0]
			leaf := filepath.Base(r.resolved)
			// This is uncertainty denial, never an assertion of location equivalence.
			nonASCII := func(s string) bool { return strings.IndexFunc(s, func(r rune) bool { return r > 127 }) >= 0 }
			if strings.EqualFold(first, leaf) || nonASCII(first) || nonASCII(leaf) {
				return false, errCensusLocationUnresolved
			}
		}
	}
	return false, nil
}

// CensusLocations provides only denial evidence for native owner-selected paths.
func (i *ExecutableInventory) CensusLocations(ctx context.Context, projectRoot string) (func(context.Context, string) (bool, error), error) {
	if i == nil {
		return nil, errCensusLocationUnresolved
	}
	if err := i.validateHostImage(ctx); err != nil {
		return nil, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	var roots []censusLocationRoot
	for index, path := range []string{projectPluginDirectory(projectRoot), userPluginDirectory(home), i.cacheRoot} {
		root, err := censusRootLocation(ctx, path, index < 2)
		if err != nil {
			return nil, err
		}
		roots = append(roots, root)
	}
	hostResolved, _, err := censusResolveLocation(i.hostPath)
	if err != nil {
		return nil, err
	}
	return func(callCtx context.Context, raw string) (bool, error) {
		if err := i.validateHostImage(callCtx); err != nil {
			return false, err
		}
		resolved, prefix, err := censusResolveLocation(raw)
		if err != nil {
			return false, err
		}
		if raw == i.hostPath || resolved == hostResolved {
			return true, nil
		}
		for index, root := range roots {
			current, err := censusRootLocation(callCtx, root.lexical, index < 2)
			if err != nil {
				return false, err
			}
			if current.absent != root.absent || current.resolved != root.resolved || root.info != nil && !os.SameFile(root.info, current.info) {
				return false, errCensusLocationUnresolved
			}
			hit, err := root.contains(raw, resolved, prefix)
			if hit || err != nil {
				return hit, err
			}
		}
		if err := callCtx.Err(); err != nil {
			return false, err
		}
		return censusAncestorCacheLocation(callCtx, resolved)
	}, nil
}

// Surviving materializer evidence is owned by the existing marker/manifest
// reader. Partial evidence refuses; it is never promoted to foreignness.
func censusAncestorCacheLocation(ctx context.Context, path string) (bool, error) {
	for entry := filepath.Dir(path); ; entry = filepath.Dir(entry) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		marker, raw, err := readMarkerSnapshot(entry)
		if err != nil {
			return false, err
		}
		if marker != nil {
			_, err := cacheEntryExecutable(ctx, entry, "")
			return err == nil, err
		}
		if raw != nil {
			return false, errCensusLocationUnresolved
		}
		if filepath.Dir(entry) == entry {
			break
		}
	}
	return false, nil
}
