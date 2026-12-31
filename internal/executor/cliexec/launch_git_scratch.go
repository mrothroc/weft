package cliexec

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"wefthq.dev/weft/core/executor"
)

type managedLaunchGitKey struct{}

// WithManagedLaunchGit carries the managed workspace facts already verified by
// run composition. Only a bound ad hoc launch can use them for fixture pushes.
func WithManagedLaunchGit(ctx context.Context, facts *executor.ManagedWorkspaceGit) context.Context {
	// A nested, unmanaged invocation must not inherit the enclosing workspace.
	if facts == nil {
		return context.WithValue(ctx, managedLaunchGitKey{}, nil)
	}
	return context.WithValue(ctx, managedLaunchGitKey{}, *facts)
}

type launchGitScratch struct {
	privateStore bool
	parent       *os.Root
	info         os.FileInfo
	dir          string
	common       string
}

func (v *launchGitVerification) prepareAdhocScratch(workspace, gitdir string, launch *AdhocLaunchScratch) error {
	binding, bound := executor.LeaseBindingFromContext(v.parent)
	facts, managed := v.parent.Value(managedLaunchGitKey{}).(executor.ManagedWorkspaceGit)
	if !bound || binding.Run.Placement != "adhoc" || !managed || facts.RootDir != workspace || facts.GitDir != gitdir {
		return nil
	}
	_, err := runLaunchGitStep(v, launchGitScopedConfig, func() (struct{}, error) {
		parent := os.TempDir()
		if launch != nil {
			var err error
			parent, err = launch.PrepareParent()
			if err != nil {
				return struct{}{}, err
			}
		}
		scratch, err := newLaunchGitScratch(facts, parent, launch != nil)
		v.scratch = scratch
		if launch == nil {
			// An unusable ambient temp parent leaves the strict Git guard in effect.
			return struct{}{}, nil
		}
		return struct{}{}, err
	}, nil)
	return err
}

func newLaunchGitScratch(facts executor.ManagedWorkspaceGit, requested string, requirePhysical bool) (*launchGitScratch, error) {
	parent, err := filepath.EvalSymlinks(requested)
	if err != nil || (requirePhysical && parent != requested) || !filepath.IsAbs(parent) || strings.ContainsAny(parent, "\r\n") || !outsideManagedGit(parent, facts) {
		return nil, fmt.Errorf("invalid engine scratch parent %q", requested)
	}
	root, err := os.OpenRoot(parent)
	if err != nil {
		return nil, fmt.Errorf("open engine scratch parent %q: %w", parent, err)
	}
	dir, err := os.MkdirTemp(parent, "weft-engine-*")
	if err != nil {
		_ = root.Close()
		return nil, fmt.Errorf("allocate engine scratch in %q: %w", parent, err)
	}
	name := filepath.Base(dir)
	info, err := root.Lstat(name)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		_ = root.Remove(name)
		_ = root.Close()
		return nil, fmt.Errorf("invalid engine scratch directory %q", dir)
	}
	scratch := &launchGitScratch{parent: root, info: info, dir: dir, common: facts.CommonDir, privateStore: facts.PrivateStore}
	if err := root.Mkdir(scratch.tempName(), 0700); err != nil {
		scratch.close(false)
		return nil, fmt.Errorf("create engine temp directory in %q: %w", dir, err)
	}
	return scratch, nil
}

func outsideManagedGit(parent string, facts executor.ManagedWorkspaceGit) bool {
	var protected []os.FileInfo
	paths := []string{facts.RootDir, facts.SourceRoot, facts.CommonDir}
	if facts.PrivateStore {
		paths = append(paths, filepath.Dir(facts.RootDir), facts.SourceCommonDir)
	}
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			return false
		}
		protected = append(protected, info)
	}
	for dir := parent; ; dir = filepath.Dir(dir) {
		info, err := os.Stat(dir)
		if err != nil {
			return false
		}
		for _, candidate := range protected {
			if os.SameFile(info, candidate) {
				return false
			}
		}
		if dir == filepath.Dir(dir) {
			return true
		}
	}
}

func (s *launchGitScratch) close(retain bool) {
	defer func() { _ = s.parent.Close() }()
	name := filepath.Base(s.dir)
	if info, err := s.parent.Lstat(name); !retain && err == nil && os.SameFile(info, s.info) {
		_ = s.parent.RemoveAll(name)
	}
}

func (s *launchGitScratch) tempName() string {
	return filepath.Join(filepath.Base(s.dir), "tmp")
}

// AdhocPaths gives scratch preparation the engine's actual path selectors
// without exposing tokens or the rest of the selected environment.
type AdhocPaths struct{ Home, CodexHome, Temp, GoTemp string }

func selectedAdhocPaths(env []string) (p AdhocPaths) {
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		switch key {
		case "HOME":
			p.Home = value
		case "CODEX_HOME":
			p.CodexHome = value
		case "TMPDIR":
			p.Temp = value
		case "GOTMPDIR":
			p.GoTemp = value
		}
	}
	return p
}

func (s *launchGitScratch) prepareLaunch(launch *AdhocLaunchScratch, paths AdhocPaths) ([]string, RunEnvironmentPaths, error) {
	if s == nil {
		return nil, RunEnvironmentPaths{}, errors.New("engine launch requires verified ad hoc scratch")
	}
	name := filepath.Base(s.dir)
	info, err := s.parent.Lstat(name)
	if err != nil || !os.SameFile(info, s.info) {
		return nil, RunEnvironmentPaths{}, fmt.Errorf("engine scratch directory changed: %q", s.dir)
	}
	allocation, err := s.parent.OpenRoot(name)
	if err != nil {
		return nil, RunEnvironmentPaths{}, err
	}
	defer func() { _ = allocation.Close() }()
	opened, err := allocation.Stat(".")
	if err != nil || !os.SameFile(opened, s.info) {
		return nil, RunEnvironmentPaths{}, fmt.Errorf("engine scratch directory changed: %q", s.dir)
	}
	info, err = allocation.Lstat("tmp")
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return nil, RunEnvironmentPaths{}, fmt.Errorf("invalid engine temp directory in %q", s.dir)
	}
	temp, err := allocation.OpenRoot("tmp")
	if err != nil {
		return nil, RunEnvironmentPaths{}, err
	}
	defer func() { _ = temp.Close() }()
	opened, err = temp.Stat(".")
	if err != nil || !os.SameFile(opened, info) || opened.Mode().Perm() != 0700 {
		return nil, RunEnvironmentPaths{}, fmt.Errorf("engine temp directory changed in %q", s.dir)
	}
	return launch.Prepare(temp, paths)
}

var gitWildmatchLiteral = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`)
var gitSubsectionLiteral = strings.NewReplacer(`\`, `\\`, `"`, `\"`)

func (s *launchGitScratch) configEnv(remotes []string, reset bool) ([]string, error) {
	temp := filepath.Join(s.parent.Name(), s.tempName())
	child := []string{"TMPDIR=" + temp, "GOTMPDIR=" + temp}
	pairs := append([][2]string(nil), baseLaunchGitConfig...)
	if s.privateStore {
		// Global and system config are disabled and the private config is checked.
		pairs = slices.DeleteFunc(pairs, func(pair [2]string) bool { return pair[0] == "credential.helper" })
	}
	prefix := temp + "/"
	filePrefix := (&url.URL{Scheme: "file", Path: prefix}).String()
	pairs = append(pairs, [2]string{"url." + prefix + ".pushInsteadOf", prefix}, [2]string{"url." + filePrefix + ".pushInsteadOf", filePrefix})
	if len(remotes) != 0 {
		var config strings.Builder
		for _, remote := range remotes {
			fmt.Fprintf(&config, "[remote \"%s\"]\n", gitSubsectionLiteral.Replace(remote))
			if reset {
				config.WriteString("\tpushurl =\n")
			}
			fmt.Fprintf(&config, "\tpushurl = %s\n", deniedPushURL)
		}
		const filename = "push-guard.gitconfig"
		if err := s.parent.WriteFile(filepath.Join(filepath.Base(s.dir), filename), []byte(config.String()), 0600); err != nil {
			return nil, unavailableGit("scoped_config_failed", nil)
		}
		path, common := filepath.Join(s.dir, filename), gitWildmatchLiteral.Replace(s.common)
		pairs = append(pairs, [2]string{"includeIf.gitdir:" + common + ".path", path}, [2]string{"includeIf.gitdir:" + common + "/worktrees/*.path", path})
	}
	return countedGitConfigEnv(child, pairs), nil
}
