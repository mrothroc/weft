// Command prune-bundled-cache lists — and only with --apply deletes — bundled
// plugin cache entries that no installed host binary references.
//
// The cache root is the one the host materializer uses; it is read through
// plugin.BundledCacheRoot rather than recomputed here (WEFT_BUNDLED_PLUGIN_CACHE
// when set, else the WEFT_RUNTIME_DIR-derived runtime cache, else the
// home-relative default). An entry is <root>/<plugin>/<version>-<short-digest>.
// Persistent lock files live at <root>/<plugin>.lock and in-flight extractions at
// <root>/<plugin>/.tmp-extract-*.
//
// "Referenced" is decided by probing host binaries rather than recomputing a
// payload digest: each probe runs `<binary> plugin list` with
// WEFT_BUNDLED_PLUGIN_CACHE pointed at a fresh temporary directory and records
// every entry that binary materializes there. A probe that fails, or that
// materializes nothing, aborts the run rather than pruning against a degenerate
// referenced set.
//
// Exit codes: 0 success (including a missing cache root); 1 a refusal, an
// unreadable tree, or a failed probe; 2 a bad invocation.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

const (
	markerName       = ".weft-materialized.json"
	lockSuffix       = ".lock"
	tmpExtractPrefix = ".tmp-extract-"
	probeTimeout     = 60 * time.Second
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// probeFunc resolves the cache-entry keys a host binary references.
type probeFunc func(ctx context.Context, binary string) ([]string, error)

// stringList is a repeatable string flag.
type stringList []string

func (list *stringList) String() string { return strings.Join(*list, ",") }

func (list *stringList) Set(value string) error {
	if value == "" {
		return errors.New("empty value")
	}
	*list = append(*list, value)
	return nil
}

// run is the entry point; tests exercise it directly so the real probe path is
// covered.
func run(args []string, stdout, stderr io.Writer) int {
	return runWith(args, stdout, stderr, probeHostBinary)
}

func runWith(args []string, stdout, stderr io.Writer, probe probeFunc) int {
	flags := flag.NewFlagSet("prune-bundled-cache", flag.ContinueOnError)
	flags.SetOutput(stderr)
	cacheDir := flags.String("cache-dir", "", "cache root to prune (defaults to the resolved bundled cache root)")
	var hostBinaries stringList
	flags.Var(&hostBinaries, "host-binary", "host binary to probe for referenced entries (repeatable; defaults to every weft on PATH)")
	apply := flags.Bool("apply", false, "delete unreferenced entries; without it the run only lists them")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "unexpected arguments: %s\n", strings.Join(flags.Args(), " "))
		return 2
	}

	expected, err := expectedCacheRoot()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "resolving the bundled cache root: %v\n", err)
		return 1
	}
	expected, err = canonicalPath(expected)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "resolving the bundled cache root: %v\n", err)
		return 1
	}
	root := expected
	if *cacheDir != "" {
		given, err := canonicalPath(*cacheDir)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "resolving --cache-dir: %v\n", err)
			return 1
		}
		if given != expected {
			_, _ = fmt.Fprintf(stderr, "refusing --cache-dir %q: it is not the expected cache root %q\n", *cacheDir, expected)
			return 1
		}
	}

	info, err := os.Stat(root)
	if errors.Is(err, os.ErrNotExist) {
		_, _ = fmt.Fprintf(stdout, "nothing to prune: %s does not exist\n", root)
		return 0
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "reading the cache root %s: %v\n", root, err)
		return 1
	}
	if !info.IsDir() {
		_, _ = fmt.Fprintf(stderr, "cache root %s is not a directory\n", root)
		return 1
	}

	binaries := []string(hostBinaries)
	if len(binaries) == 0 {
		binaries, err = hostBinariesOnPath()
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "finding host binaries on PATH: %v\n", err)
			return 1
		}
	}
	if len(binaries) == 0 {
		_, _ = fmt.Fprintln(stderr, "no host binaries to probe: pass --host-binary or put weft on PATH")
		return 1
	}
	// The probe runs the binary with an isolated working directory, so resolve
	// every relative path once here; both the exec and the error messages then
	// carry the absolute path.
	for i, binary := range binaries {
		absolute, err := filepath.Abs(binary)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "resolving host binary %s: %v\n", binary, err)
			return 1
		}
		binaries[i] = absolute
	}

	referenced := make(map[string]bool)
	for _, binary := range binaries {
		ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
		entries, err := probe(ctx, binary)
		cancel()
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "probing %s: %v\n", binary, err)
			return 1
		}
		if len(entries) == 0 {
			_, _ = fmt.Fprintf(stderr, "probing %s produced no referenced entries; refusing to prune\n", binary)
			return 1
		}
		for _, entry := range entries {
			referenced[entry] = true
		}
	}

	candidates, err := listCandidates(root)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "reading the cache root %s: %v\n", root, err)
		return 1
	}
	var unreferenced []candidate
	for _, candidate := range candidates {
		if !referenced[candidate.plugin+"/"+candidate.entry] {
			unreferenced = append(unreferenced, candidate)
		}
	}

	for _, candidate := range unreferenced {
		_, _ = fmt.Fprintln(stdout, candidate.path)
	}
	if !*apply {
		_, _ = fmt.Fprintf(stdout, "dry run: %d unreferenced entries (pass --apply to delete)\n", len(unreferenced))
		return 0
	}

	deleted := 0
	exitCode := 0
	for _, candidate := range unreferenced {
		held, err := plugin.TryWithBundledCacheLock(root, candidate.plugin, func() error {
			return removeCandidate(root, candidate)
		})
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "deleting %s under bundled cache lock: %v\n", candidate.path, err)
			return 1
		}
		if !held {
			_, _ = fmt.Fprintf(stderr, "skipped (locked): %s\n", candidate.path)
			exitCode = 1
			continue
		}
		deleted++
	}
	_, _ = fmt.Fprintf(stdout, "deleted %d entries\n", deleted)
	return exitCode
}

// expectedCacheRoot returns the cache root the host materializer uses, through
// the host's own exported resolution rather than a copy of its rule.
func expectedCacheRoot() (string, error) {
	return plugin.BundledCacheRoot()
}

// canonicalPath returns an absolute path with symlinks resolved along its
// longest existing prefix, so a cache root that does not exist yet still
// compares predictably.
func canonicalPath(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return resolveExisting(absolute), nil
}

func resolveExisting(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	parent := filepath.Dir(path)
	if parent == path {
		return path
	}
	return filepath.Join(resolveExisting(parent), filepath.Base(path))
}

// hostBinariesOnPath returns every distinct executable named weft on PATH,
// deduplicated by its symlink-resolved target.
func hostBinariesOnPath() ([]string, error) {
	seen := make(map[string]bool)
	var binaries []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" {
			continue
		}
		candidate := filepath.Join(dir, "weft")
		info, err := os.Stat(candidate) //nolint:gosec // candidate is <PATH dir>/weft, only stat-ed, never opened or written
		if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
			continue
		}
		key := candidate
		if resolved, err := filepath.EvalSymlinks(candidate); err == nil {
			key = resolved
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		binaries = append(binaries, candidate)
	}
	return binaries, nil
}

// probeHostBinary runs `<binary> plugin list` against a throwaway cache and
// returns the entry keys that binary materialized there.
func probeHostBinary(ctx context.Context, binary string) (entries []string, err error) {
	workDir, err := os.MkdirTemp("", "prune-bundled-cache-cwd-")
	if err != nil {
		return nil, fmt.Errorf("creating probe working directory: %w", err)
	}
	defer func() {
		if cleanupErr := os.RemoveAll(workDir); cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("removing probe working directory: %w", cleanupErr))
		}
	}()
	probeCache := filepath.Join(workDir, "cache")
	command := exec.CommandContext(ctx, binary, "plugin", "list")
	command.Dir = workDir
	command.Env = replaceEnv("WEFT_BUNDLED_PLUGIN_CACHE", probeCache)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		reason := strings.TrimSpace(stderr.String())
		if reason == "" {
			return nil, fmt.Errorf("running %s plugin list: %w", binary, err)
		}
		return nil, fmt.Errorf("running %s plugin list: %w: %s", binary, err, reason)
	}
	// The binary may use either protocol. Both destinations are inside this
	// throwaway directory, independent of the operator's cache generations.
	for _, root := range []string{probeCache, probeCache + runtimepath.BundledCacheGenerationSuffix} {
		found, err := materializedEntries(root)
		if err != nil {
			return nil, err
		}
		entries = append(entries, found...)
	}
	return entries, nil
}

// replaceEnv returns the current environment with key set to value exactly once.
func replaceEnv(key, value string) []string {
	prefix := key + "="
	environment := make([]string, 0, len(os.Environ())+1)
	replaced := false
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, prefix) {
			if !replaced {
				environment = append(environment, prefix+value)
				replaced = true
			}
			continue
		}
		environment = append(environment, entry)
	}
	if !replaced {
		environment = append(environment, prefix+value)
	}
	return environment
}

// materializedEntries collects "<plugin>/<entry>" keys under a cache root whose
// entry holds the materialization marker.
func materializedEntries(root string) ([]string, error) {
	plugins, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading probe cache: %w", err)
	}
	var entries []string
	for _, plugin := range plugins {
		if !plugin.IsDir() {
			continue
		}
		pluginDir := filepath.Join(root, plugin.Name())
		children, err := os.ReadDir(pluginDir)
		if err != nil {
			return nil, fmt.Errorf("reading probe cache plugin directory: %w", err)
		}
		for _, child := range children {
			if !child.IsDir() {
				continue
			}
			marker := filepath.Join(pluginDir, child.Name(), markerName)
			if info, err := os.Stat(marker); err == nil && !info.IsDir() {
				entries = append(entries, plugin.Name()+"/"+child.Name())
			}
		}
	}
	sort.Strings(entries)
	return entries, nil
}

type candidate struct {
	plugin string
	entry  string
	path   string
}

// listCandidates returns the real entry directories two levels below root,
// skipping lock directories, in-flight extractions, symlinks and plain files.
func listCandidates(root string) ([]candidate, error) {
	plugins, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var candidates []candidate
	for _, plugin := range plugins {
		if strings.HasSuffix(plugin.Name(), lockSuffix) || !plugin.IsDir() {
			continue
		}
		pluginDir := filepath.Join(root, plugin.Name())
		info, err := os.Lstat(pluginDir)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			continue
		}
		children, err := os.ReadDir(pluginDir)
		if err != nil {
			return nil, err
		}
		for _, child := range children {
			if strings.HasPrefix(child.Name(), tmpExtractPrefix) || !child.IsDir() {
				continue
			}
			path := filepath.Join(pluginDir, child.Name())
			info, err := os.Lstat(path)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				return nil, err
			}
			if !info.IsDir() {
				continue
			}
			candidates = append(candidates, candidate{
				plugin: plugin.Name(),
				entry:  child.Name(),
				path:   path,
			})
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].plugin != candidates[j].plugin {
			return candidates[i].plugin < candidates[j].plugin
		}
		return candidates[i].entry < candidates[j].entry
	})
	return candidates, nil
}

// removeCandidate re-verifies the deletion target immediately before removing
// it: exactly two path components below the resolved root, and not a symlink.
func removeCandidate(root string, candidate candidate) error {
	relative, err := filepath.Rel(root, candidate.path)
	if err != nil {
		return fmt.Errorf("refusing to delete a path outside the cache root: %w", err)
	}
	parts := strings.Split(relative, string(filepath.Separator))
	if len(parts) != 2 || parts[0] == ".." || parts[1] == ".." || parts[0] == "." || parts[1] == "." {
		return fmt.Errorf("refusing to delete %s: not exactly two levels below the cache root", candidate.path)
	}
	info, err := os.Lstat(candidate.path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to delete %s: it is a symlink", candidate.path)
	}
	if !info.IsDir() {
		return fmt.Errorf("refusing to delete %s: it is not a directory", candidate.path)
	}
	return os.RemoveAll(candidate.path)
}
