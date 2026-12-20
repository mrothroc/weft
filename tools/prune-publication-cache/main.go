// Command prune-publication-cache removes prospective private module-cache
// directories under <base>/.weft-publication that do not match this checkout's
// current prospective digest.
//
// internal/scripts/publication-cache keys one private module cache per
// prospective checksum: the git hash of the core and sdlc-contract lines of
// go.sum. A version bump selects a new key, so the previous key directory
// stays behind, and each key directory is a full private module cache. The
// current path is read from that script — the single source of truth for the
// digest — rather than recomputed here. Its parent is the publication root and
// its base name is the digest to keep; -cache-path supplies the path directly
// so tests never touch the real module cache.
//
// This is an EXPLICIT maintainer command. It is deliberately never called from
// prepare-publication-modules or any gate: other checkouts on the same host may
// pin other prospective digests, and removing them would force a re-download
// every time the maintainer switches checkouts.
//
// Usage:
//
//	go run ./tools/prune-publication-cache
//	go run ./tools/prune-publication-cache -dry-run      # print only
//	PRUNE_DRY_RUN=1 make prune-publication-cache         # print only
//
// Exit codes: 0 success (including a missing publication root); 1 a genuine
// finding (a child could not be removed, or an unexpected symlink or
// non-directory child was skipped); 2 could not evaluate (bad invocation or an
// unusable publication root).
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

const (
	// publicationDirName is the single definition of the publication root's
	// directory name; the validator and the default resolver both use it.
	publicationDirName = ".weft-publication"
	// publishedModulesEnv makes internal/scripts/publication-cache print the
	// plain module cache instead of a prospective digest directory. The default
	// resolver strips it from the child so it always learns the prospective path.
	publishedModulesEnv = "WEFT_CHECK_PUBLISHED_MODULES"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run is the entry point; tests exercise it directly so the confinement and
// removal path is covered without executing the real module cache.
func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("prune-publication-cache", flag.ContinueOnError)
	flags.SetOutput(stderr)
	cachePath := flags.String("cache-path", "", "current publication cache path (default: resolved through internal/scripts/publication-cache)")
	dryRun := flags.Bool("dry-run", false, "print what would be removed without removing anything")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		_, _ = fmt.Fprintln(stderr, "prune-publication-cache: unexpected arguments:", strings.Join(flags.Args(), " "))
		return 2
	}
	dry := *dryRun || os.Getenv("PRUNE_DRY_RUN") == "1"

	resolved := *cachePath
	if resolved == "" {
		var err error
		resolved, err = currentCachePath()
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "prune-publication-cache: %v\n", err)
			return 2
		}
	}
	return prune(resolved, dry, stdout, stderr)
}

// currentCachePath executes internal/scripts/publication-cache, the single
// owner of the prospective digest, and returns the path it prints.
func currentCachePath() (string, error) {
	root, err := findRepoRoot()
	if err != nil {
		return "", err
	}
	return currentCachePathIn(root)
}

// currentCachePathIn resolves the script under root and validates its output,
// so a future mode that prints another shape refuses instead of deleting. The
// child never sees publishedModulesEnv: that variable switches the script to the
// plain module cache, whose parent is not the publication root.
func currentCachePathIn(root string) (string, error) {
	script := filepath.Join(root, "internal", "scripts", "publication-cache")
	cmd := exec.Command(script) // #nosec G702 -- fixed repository script path, no shell.
	cmd.Env = withoutEnv(os.Environ(), publishedModulesEnv)
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("running %s: %w", script, err)
	}
	path := strings.TrimSpace(string(out))
	if err := validateCachePath(path); err != nil {
		return "", fmt.Errorf("%s printed %q: %w", script, path, err)
	}
	return path, nil
}

// withoutEnv returns env without every entry for key.
func withoutEnv(env []string, key string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env))
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			continue
		}
		out = append(out, entry)
	}
	return out
}

// validateCachePath checks the shape of a prospective cache path without
// touching the filesystem: absolute and clean, directly under a
// .weft-publication root, and named as a 40-character lowercase hex git object
// id.
func validateCachePath(path string) error {
	if path == "" {
		return errors.New("cache path is empty")
	}
	if !filepath.IsAbs(path) {
		return fmt.Errorf("cache path %q is not absolute", path)
	}
	if filepath.Clean(path) != path {
		return fmt.Errorf("cache path %q is not clean", path)
	}
	if filepath.Base(filepath.Dir(path)) != publicationDirName {
		return fmt.Errorf("cache path %q is not directly under a %s directory", path, publicationDirName)
	}
	if !isDigestName(filepath.Base(path)) {
		return fmt.Errorf("cache path %q does not end in a 40-character lowercase hex id", path)
	}
	return nil
}

// isDigestName reports whether name is a 40-character lowercase hexadecimal git
// object id, the form internal/scripts/publication-cache produces.
func isDigestName(name string) bool {
	if len(name) != 40 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// findRepoRoot walks up from the current directory to the module root.
func findRepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("could not find repository root (no go.mod found)")
		}
		dir = parent
	}
}

// prune removes every stale direct child of the publication root while keeping
// the current digest. Everything is done through an os.Root confined to the
// publication root, so no child removal can escape it.
func prune(cachePath string, dry bool, stdout, stderr io.Writer) int {
	// Validate the path's shape before any filesystem access so a wrong root can
	// never be pruned.
	if err := validateCachePath(cachePath); err != nil {
		return failf(stderr, 2, "%v", err)
	}
	pub := filepath.Dir(cachePath)
	base := filepath.Dir(pub)
	// A missing module-cache base means the path was misresolved; that is a
	// refusal, not an empty cache. A missing publication root whose base exists
	// is simply nothing to prune.
	baseInfo, err := os.Stat(base)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return failf(stderr, 2, "publication root %s is missing its parent %s", pub, base)
		}
		return failf(stderr, 2, "stat publication root parent %s: %v", base, err)
	}
	if !baseInfo.IsDir() {
		return failf(stderr, 2, "publication root parent %s is not a directory", base)
	}
	info, err := os.Lstat(pub)
	if errors.Is(err, fs.ErrNotExist) {
		_, _ = fmt.Fprintf(stdout, "prune-publication-cache: kept %s (not present)\n", filepath.Base(cachePath))
		return 0
	}
	if err != nil {
		return failf(stderr, 2, "stat publication root %s: %v", pub, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return failf(stderr, 2, "publication root %s is a symlink", pub)
	}
	if !info.IsDir() {
		return failf(stderr, 2, "publication root %s is not a directory", pub)
	}

	root, err := os.OpenRoot(pub)
	if err != nil {
		return failf(stderr, 2, "open publication root %s: %v", pub, err)
	}
	defer func() { _ = root.Close() }()

	entries, err := readRootDir(root, ".")
	if err != nil {
		return failf(stderr, 2, "read publication root %s: %v", pub, err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })

	keep := filepath.Base(cachePath)
	kept := false
	status := 0
	for _, entry := range entries {
		name := entry.Name()
		childInfo, err := root.Lstat(name)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "prune-publication-cache: stat %s: %v\n", filepath.Join(pub, name), err)
			status = 1
			continue
		}
		// Only act on direct children. Never follow a child link out of the tree.
		if childInfo.Mode()&os.ModeSymlink != 0 {
			_, _ = fmt.Fprintf(stderr, "prune-publication-cache: skipped symlink %s\n", filepath.Join(pub, name))
			status = 1
			continue
		}
		if !childInfo.IsDir() {
			_, _ = fmt.Fprintf(stderr, "prune-publication-cache: skipped non-directory %s\n", filepath.Join(pub, name))
			status = 1
			continue
		}
		// Only digest directories are prospective caches. Any other child is
		// reported and left in place, never removed.
		if !isDigestName(name) {
			_, _ = fmt.Fprintf(stderr, "prune-publication-cache: skipped non-digest %s\n", filepath.Join(pub, name))
			status = 1
			continue
		}
		if name == keep {
			_, _ = fmt.Fprintf(stdout, "prune-publication-cache: kept %s\n", name)
			kept = true
			continue
		}
		if dry {
			_, _ = fmt.Fprintf(stdout, "prune-publication-cache: would remove %s\n", name)
			continue
		}
		if err := removeTree(root, name); err != nil {
			_, _ = fmt.Fprintf(stderr, "prune-publication-cache: could not remove %s: %v\n", filepath.Join(pub, name), err)
			status = 1
			continue
		}
		_, _ = fmt.Fprintf(stdout, "prune-publication-cache: removed %s\n", name)
	}
	if !kept {
		_, _ = fmt.Fprintf(stdout, "prune-publication-cache: kept %s (not present)\n", keep)
	}
	return status
}

// removeTree removes name beneath root. A symlink is removed as a link; if
// removal fails, real directories in the tree are made owner-writable and
// removal is retried, the way `go clean -modcache` handles read-only caches.
// The recursion never follows a symlink and never escapes root.
func removeTree(root *os.Root, name string) error {
	info, err := root.Lstat(name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return root.Remove(name)
	}
	if err := root.RemoveAll(name); err == nil {
		return nil
	}
	makeOwnerWritable(root, name)
	return root.RemoveAll(name)
}

// makeOwnerWritable adds owner rwx to every real directory in the tree, never
// following a symlink and never escaping root.
func makeOwnerWritable(root *os.Root, name string) {
	info, err := root.Lstat(name)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return
	}
	if info.Mode().Perm()&0o700 != 0o700 {
		_ = root.Chmod(name, info.Mode().Perm()|0o700)
	}
	dir, err := root.Open(name)
	if err != nil {
		return
	}
	entries, err := dir.ReadDir(-1)
	_ = dir.Close()
	if err != nil {
		return
	}
	for _, entry := range entries {
		makeOwnerWritable(root, filepath.Join(name, entry.Name()))
	}
}

func readRootDir(root *os.Root, name string) ([]fs.DirEntry, error) {
	dir, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	return dir.ReadDir(-1)
}

func failf(stderr io.Writer, code int, format string, args ...any) int {
	_, _ = fmt.Fprintf(stderr, "prune-publication-cache: "+format+"\n", args...)
	return code
}
