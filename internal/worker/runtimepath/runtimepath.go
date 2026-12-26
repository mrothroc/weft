// Package runtimepath owns the non-secret worker runtime layout. Credential
// stores and project-owned databases do not follow this override.
package runtimepath

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

const Env = "WEFT_RUNTIME_DIR"

const (
	BundledCacheGenerationSuffix = "-v2"
	BundledCacheDirectory        = "bundled-plugins" + BundledCacheGenerationSuffix
)

// AuthorityEnv selects persistent host authority state, never disposable runtime.
const AuthorityEnv = "WEFT_ADHOC_AUTHORITY_ROOT"

// defaultAuthorityRootName labels the HOME-derived authority root, which is not
// controlled by an environment variable. It must not suggest WEFT_RUNTIME_DIR.
const defaultAuthorityRootName = "ad hoc authority root"

// Layout is a resolved worker pool. Only Resolve constructs default paths.
type Layout struct {
	Root       string
	Overridden bool
	original   string
}

func (l Layout) RuntimeOwners() string    { return filepath.Join(l.Root, "run-owners") }
func (l Layout) Workers() string          { return filepath.Join(l.Root, "workers") }
func (l Layout) Workspaces() string       { return filepath.Join(l.Root, "workspaces") }
func (l Layout) FleetGitCache() string    { return filepath.Join(l.Root, "cache", "fleet-git") }
func (l Layout) PruneReports() string     { return filepath.Join(l.Root, "worktree-prune-reports") }
func (l Layout) BundledCache() string     { return filepath.Join(l.Root, "cache", BundledCacheDirectory) }
func (l Layout) AdhocEffectLocks() string { return filepath.Join(l.Root, "adhoc-effect-locks") }

// AdhocStateRoots holds run state for ad hoc dispatches whose source is not a
// weft project, keyed by the canonical source path so no source directory is
// written.
func (l Layout) AdhocStateRoots() string { return filepath.Join(l.Root, "adhoc-states") }

// AdhocStateRoot is one keyed ad hoc run-state root under AdhocStateRoots.
func (l Layout) AdhocStateRoot(key string) string {
	return filepath.Join(l.AdhocStateRoots(), key)
}

// HostGoCache is outside all managed engine write grants.
func (l Layout) HostGoCache() string { return filepath.Join(l.Root, "host-go-cache") }

func (l Layout) CodexGoBuildCache() string { return filepath.Join(l.Root, "codex-go-build") }
func (l Layout) CodexEngineTemp() string   { return filepath.Join(l.Root, "codex-engine-tmp") }

// TmpdirAllocations is the private root under which tmpdir workers allocate
// each bound lease. Worker processes sharing this runtime root share it.
func (l Layout) TmpdirAllocations() string { return filepath.Join(l.Root, "tmpdir-allocations") }
func (l Layout) WorkspaceRecoveryEvidence() string {
	return filepath.Join(l.Root, "workspace-recovery-evidence")
}

// Current resolves the process's selected pool without creating anything. An
// override is independent of HOME and cannot fall back on invalid input.
func Current(supplied ...Inputs) (Layout, error) {
	if len(supplied) > 0 {
		return supplied[0].Layout()
	}
	return Capture().Layout()
}

// ValidateCurrentForProject checks the current explicit runtime selection and
// checkout without creating anything. An unset selection remains a no-op here:
// default resolution belongs to startup, preserving its existing refusal order.
func ValidateCurrentForProject(ctx context.Context, supplied ...Inputs) error {
	return validateCurrentForProject(ctx, os.Getwd, supplied...)
}

func validateCurrentForProject(ctx context.Context, directory func() (string, error), supplied ...Inputs) error {
	inputs := Inputs{}
	if len(supplied) > 0 {
		inputs = supplied[0]
	} else {
		inputs = Capture()
	}
	override := inputs.RuntimeDir
	if override == "" {
		return nil
	}
	project, err := directory()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err = inputs.ResolveForProject(ctx, project)
	return err
}

// AuthorityTestIsolationRequiredError prevents test processes from resolving
// authority state in a non-temporary HOME.
type AuthorityTestIsolationRequiredError struct{}

func (*AuthorityTestIsolationRequiredError) Error() string {
	return "adhoc_authority_test_isolation_required: use an explicit temporary issuer directory or runtimeenv.Run in TestMain with a private temporary HOME"
}

func (*AuthorityTestIsolationRequiredError) ErrorKind() string {
	return "adhoc_authority_test_isolation_required"
}

// Follow internal/plugin's bundled_cache_test_isolation_required guard precedent.
var authorityRootTesting = testing.Testing

// AuthorityRoot resolves independently retained authority state through the same
// HOME/default-layout resolver as host runtime paths. It deliberately remains
// outside the disposable WEFT_RUNTIME_DIR pool; runtimeenv isolates both HOME
// and that pool, so test authorities stay under the isolated test home.
func AuthorityRoot() (string, error) { return authorityRoot(true) }

// ExistingAuthorityRoot resolves the same persistent layout without creating it.
func ExistingAuthorityRoot() (string, error) { return authorityRoot(false) }

// CandidateAuthorityRoot validates the persistent destination without creating it.
func CandidateAuthorityRoot() (string, error) { return Capture().CandidateAuthorityRoot() }

func authorityRoot(create bool) (string, error) {
	return resolveAuthorityRoot(Capture(), create, false)
}

func resolveAuthorityRoot(inputs Inputs, create, candidate bool) (string, error) {
	name := defaultAuthorityRootName
	if inputs.AuthorityDir != "" {
		name = AuthorityEnv
	}
	selectRoot := func(root string) (string, error) {
		if candidate {
			if err := privateRoot(root, name); err != nil {
				return "", err
			}
			physical, err := executor.CanonicalWorktreePath(root)
			return filepath.FromSlash(physical), err
		}
		return selectAuthorityRoot(root, create, name)
	}
	if override := inputs.AuthorityDir; override != "" {
		if !filepath.IsAbs(override) {
			return "", errors.New("WEFT_ADHOC_AUTHORITY_ROOT must be absolute")
		}
		physical, err := executor.CanonicalWorktreePath(override)
		if err != nil {
			return "", err
		}
		root := filepath.FromSlash(physical)
		if authorityRootTesting() {
			temporary, err := filepath.EvalSymlinks(inputs.TempDir)
			if err != nil {
				return "", err
			}
			relative, err := filepath.Rel(temporary, root)
			if err != nil || relative == "." || !filepath.IsLocal(relative) {
				return "", &AuthorityTestIsolationRequiredError{}
			}
		}
		return selectRoot(root)
	}
	home, err := inputs.Home, inputs.HomeErr
	if err != nil {
		return "", err
	}
	home, err = filepath.EvalSymlinks(home)
	if err != nil {
		return "", err
	}
	layout, err := Resolve("", home)
	if err != nil {
		return "", err
	}
	root := filepath.Join(filepath.Dir(layout.Root), "adhoc-authorities")
	if authorityRootTesting() {
		temporary, err := filepath.EvalSymlinks(inputs.TempDir)
		if err != nil {
			return "", err
		}
		relative, err := filepath.Rel(temporary, home)
		if err != nil || relative == "." || !filepath.IsLocal(relative) {
			return "", &AuthorityTestIsolationRequiredError{}
		}
		physical, err := executor.CanonicalWorktreePath(root)
		if err != nil {
			return "", err
		}
		relative, err = filepath.Rel(home, filepath.FromSlash(physical))
		if err != nil || relative == "." || !filepath.IsLocal(relative) {
			return "", &AuthorityTestIsolationRequiredError{}
		}
	}
	return selectRoot(root)
}
func selectAuthorityRoot(root string, create bool, name string) (string, error) {
	if create {
		return ensureAuthorityRoot(root, name)
	}
	if err := privateRoot(root, name); err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(root)
}

func ensureAuthorityRoot(root, name string) (string, error) {
	if err := privateRoot(root, name); err != nil {
		return "", err
	}
	if err := EnsurePrivateDirectory(root); err != nil {
		return "", err
	}
	if err := privateRoot(root, name); err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(root)
}

// EnsurePrivateDirectory creates a private 0700 directory chain. The path must
// be absolute and clean. Existing ancestor aliases are resolved before opening
// a root; missing suffixes cannot escape that root. Existing parents keep their
// modes. The final directory must be real, owned by the current user and 0700.
func EnsurePrivateDirectory(path string) (err error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("private directory must be a clean absolute path")
	}
	directory, relative, err := privateDirectoryParent(path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, directory.Close()) }()
	info, err := directory.Lstat(relative)
	if errors.Is(err, os.ErrNotExist) {
		if err = directory.MkdirAll(relative, 0700); err != nil {
			return err
		}
		info, err = directory.Lstat(relative)
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 || !rootOwnedByUser(info) {
		return errors.New("private directory must be real, owned by the current user and 0700")
	}
	return nil
}

// Resolve existing aliases before opening the containment boundary. Root-relative
// operations intentionally refuse absolute symlinks, including aliases that are
// valid in HOME. Only the missing local suffix is created through that boundary.
// The final component stays outside resolution so a symlink there is refused.
func privateDirectoryParent(directory string) (*os.Root, string, error) {
	ancestor, relative := filepath.Dir(directory), filepath.Base(directory)
	for {
		resolved, err := filepath.EvalSymlinks(ancestor)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return nil, "", err
			}
			parent := filepath.Dir(ancestor)
			if parent == ancestor {
				return nil, "", err
			}
			relative = filepath.Join(filepath.Base(ancestor), relative)
			ancestor = parent
			continue
		}
		if !filepath.IsAbs(resolved) || filepath.Clean(resolved) != resolved || !filepath.IsLocal(relative) {
			return nil, "", errors.New("invalid private directory ancestor")
		}
		root, err := os.OpenRoot(resolved)
		if err != nil {
			return nil, "", err
		}
		// An existing final directory is itself the nearest ancestor. Inspect it
		// without following a final symlink, then validate the opened directory.
		// Its parent need not be owned when no creation there is necessary.
		existing, err := root.Lstat(relative)
		if err == nil && existing.IsDir() {
			next, openErr := root.OpenRoot(relative)
			_ = root.Close()
			if openErr != nil {
				return nil, "", openErr
			}
			root, relative = next, "."
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			_ = root.Close()
			return nil, "", err
		}
		// Existing ancestors keep the original helper's permissions/ownership
		// policy. EnsurePrivateDirectory validates ownership on the final
		// private directory, including when that directory already exists.
		return root, relative, nil
	}
}

// Resolve preserves the historical HOME-based default exactly. Explicit roots
// are physical directories with exact 0700 permissions owned by the invoking user; missing suffixes may be created by writers.
func Resolve(override, home string) (Layout, error) {
	if override == "" {
		if !filepath.IsAbs(home) {
			return Layout{}, fmt.Errorf("worker runtime HOME must be absolute: %q", home)
		}
		return Layout{Root: filepath.Join(home, ".weft", "runtime")}, nil
	}
	if strings.TrimSpace(override) == "" || strings.ContainsRune(override, '\x00') || !filepath.IsAbs(override) {
		return Layout{}, fmt.Errorf("%s must be an absolute path: %q", Env, override)
	}
	original := filepath.Clean(override)
	if filepath.Dir(original) == original {
		return Layout{}, fmt.Errorf("%s cannot be filesystem root", Env)
	}
	if err := privateRoot(original, Env); err != nil {
		return Layout{}, err
	}
	canonical, err := executor.CanonicalWorktreePath(original)
	if err != nil {
		return Layout{}, fmt.Errorf("canonicalize worker runtime root: %w", err)
	}
	layout := Layout{Root: filepath.FromSlash(canonical), Overridden: true, original: original}
	if err := ValidateLayout(layout); err != nil {
		return Layout{}, err
	}
	return layout, nil
}

func privateRoot(path, name string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect worker runtime root %q: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s %s has mode %04o and is a symlink; replace it with a real directory owned by you, then chmod 0700 %s", name, path, info.Mode().Perm(), path)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s %s has mode %04o and is not a directory; replace it with a real directory owned by you, then chmod 0700 %s", name, path, info.Mode().Perm(), path)
	}
	if info.Mode().Perm() != 0700 {
		return fmt.Errorf("%s %s has mode %04o; it must be 0700 and owned by you (chmod 0700 %s)", name, path, info.Mode().Perm(), path)
	}
	if !rootOwnedByUser(info) {
		return fmt.Errorf("%s %s has mode %04o but is not owned by you; it must be 0700 and owned by you (chown %d %s; chmod 0700 %s)", name, path, info.Mode().Perm(), os.Getuid(), path, path)
	}
	return nil
}

// ValidateLayout refuses existing root/child aliases before a caller can write.
// Legacy defaults retain their previous permissions and path behavior.
func ValidateLayout(l Layout) error {
	if !l.Overridden {
		return nil
	}
	if !filepath.IsAbs(l.Root) || l.original == "" {
		return fmt.Errorf("invalid worker runtime layout")
	}
	if err := privateRoot(l.original, Env); err != nil {
		return err
	}
	if err := privateRoot(l.Root, Env); err != nil {
		return err
	}
	canonical, err := executor.CanonicalWorktreePath(l.original)
	if err != nil {
		return err
	}
	if filepath.FromSlash(canonical) != l.Root {
		return fmt.Errorf("worker runtime root changed physical location: %q", l.original)
	}
	for _, child := range []string{l.Workers(), l.Workspaces(), l.PruneReports(), l.BundledCache(), l.AdhocEffectLocks(), l.RuntimeOwners(), l.WorkspaceRecoveryEvidence(), l.AdhocStateRoots()} {
		if err := ValidateDescendant(l, child); err != nil {
			return err
		}
	}
	return nil
}

// ValidateDescendant validates an actual directory destination, including deeper
// cache paths. It rejects even inward-pointing symlinks below a private root.
// This is not a race-proof sandbox against concurrent same-user mutation.
func ValidateDescendant(l Layout, path string) error {
	if !l.Overridden {
		return nil
	}
	if !filepath.IsAbs(path) {
		return fmt.Errorf("runtime destination must be absolute: %q", path)
	}
	rel, err := filepath.Rel(l.Root, filepath.Clean(path))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return fmt.Errorf("runtime destination %q is outside root %q", path, l.Root)
	}
	next := l.Root
	if rel != "." {
		for _, part := range strings.Split(rel, string(os.PathSeparator)) {
			next = filepath.Join(next, part)
			info, err := os.Lstat(next)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return fmt.Errorf("inspect runtime destination %q: %w", next, err)
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("runtime directory must not be a symlink: %q", next)
			}
			if !info.IsDir() {
				return fmt.Errorf("runtime destination must be a directory: %q", next)
			}
		}
	}
	physical, err := executor.CanonicalWorktreePath(path)
	if err != nil {
		return err
	}
	if filepath.FromSlash(physical) != filepath.Clean(path) {
		return fmt.Errorf("runtime destination changed physical location: %q", path)
	}
	return nil
}

// EnsureRoot is reserved for writers. Validate all children before creating any
// directories, then recheck after creation. Readers never call this method.
func EnsureRoot(l Layout) error {
	if err := ValidateLayout(l); err != nil {
		return err
	}
	if !l.Overridden {
		return nil
	}
	if err := EnsurePrivateDirectory(l.Root); err != nil {
		return fmt.Errorf("create worker runtime root: %w", err)
	}
	return ValidateLayout(l)
}

// ResolveForProject validates an explicit runtime pool against the current Git
// checkout before CLI bootstrap can materialize its derived cache. Defaults
// retain their historical behavior; non-Git directories have no containment rule.
func ResolveForProject(ctx context.Context, override, home, project string) (Layout, error) {
	layout, err := Resolve(override, home)
	if err != nil || !layout.Overridden {
		return layout, err
	}
	return resolveLayoutForProject(ctx, layout, project, Capture().Environment)
}

func resolveLayoutForProject(ctx context.Context, layout Layout, project string, environment []string) (Layout, error) {
	command := exec.CommandContext(ctx, "git", "-C", project, "rev-parse", "--show-toplevel")
	command.Env = append(append([]string(nil), environment...), "LC_ALL=C", "LANG=C")
	output, err := command.Output()
	if err != nil {
		if ctx.Err() != nil {
			return Layout{}, ctx.Err()
		}
		// Git's explicit non-repository response is the only permissive failure.
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 128 && strings.HasPrefix(strings.TrimSpace(string(exit.Stderr)), "fatal: not a git repository") {
			return layout, nil
		}
		return Layout{}, fmt.Errorf("resolve runtime source checkout: %w", err)
	}
	source := strings.TrimSpace(string(output))
	common, err := executor.WorktreeCommonDirectory(ctx, source)
	if err != nil {
		return Layout{}, fmt.Errorf("resolve runtime Git common directory: %w", err)
	}
	if err := executor.ValidateManagedWorktreeLocation(source, common, layout.Root); err != nil {
		return Layout{}, fmt.Errorf("refusing runtime before CLI bootstrap: %w", err)
	}
	return layout, nil
}

// Landing returns the coordinator's private queue journal directory.
func (l Layout) Landing() string { return filepath.Join(l.Root, "landing") }
