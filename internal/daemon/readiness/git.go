package readiness

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/gitcompat"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

type repositoryPair struct {
	Probe
	ctx                                 context.Context
	binary, branch, common, localSource string
	width                               int
}

func (g repositoryPair) command(dir, input string, args ...string) execproc.Result {
	env := []string{
		"PATH=" + os.Getenv("PATH"), "TMPDIR=" + os.TempDir(), "LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0",
		"GIT_OPTIONAL_LOCKS=0", "GIT_ALLOW_PROTOCOL=file:https:ssh",
	}
	// Metadata inspection must see the repository's real graft path.
	if args[0] != "rev-parse" {
		env = append(env, "GIT_GRAFT_FILE="+os.DevNull)
	}
	if err := gitcompat.Check(g.ctx, g.binary, dir, env); err != nil {
		return execproc.Result{Class: execproc.StartError, Err: err}
	}
	flags := []string{
		"--no-replace-objects", "-c", "core.hooksPath=" + os.DevNull,
		"-c", "core.commitGraph=false", "-c", "core.fsmonitor=false",
		"-c", "maintenance.auto=false", "-c", "gc.auto=0",
		"-c", "advice.graftFileDeprecated=false",
	}
	return g.run(g.ctx, execproc.Spec{
		Binary: g.binary, Args: append(flags, args...), Dir: dir,
		Env: env, ReplaceEnv: true, Stdin: strings.NewReader(input),
		Timeout: time.Minute, WaitDelay: execproc.StdioWaitDelay, MaxCaptureBytes: 1 << 20,
	})
}

func cleanOutput(r execproc.Result) bool {
	return !r.StdoutTruncated && !r.StderrTruncated && r.StderrComplete
}

func success(r execproc.Result) bool {
	return cleanOutput(r) && r.Class == execproc.Success && r.Err == nil && r.ExitCode == 0 && r.Stderr == ""
}

func (g repositoryPair) read(dir string, args ...string) (string, bool) {
	r := g.command(dir, "", args...)
	return strings.TrimSuffix(r.Stdout, "\n"), success(r)
}

func (g repositoryPair) matches(dir, want string, args ...string) bool {
	got, ok := g.read(dir, args...)
	return ok && got == want
}

func physical(path string) string {
	if !filepath.IsAbs(path) {
		return ""
	}
	p, err := filepath.EvalSymlinks(path)
	if err != nil {
		return ""
	}
	return p
}

func localPath(locator string) string {
	if strings.HasPrefix(locator, "file://") {
		u, err := url.Parse(locator)
		if err != nil || u.Host != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return ""
		}
		locator = u.Path
	}
	return physical(locator)
}

func (g *repositoryPair) resolve() bool {
	g.Clone, g.Mirror = physical(g.Clone), physical(g.Mirror)
	if g.Clone == "" || g.Mirror == "" || g.Upstream == "" {
		return false
	}
	g.localSource = localPath(g.Upstream)
	if g.localSource == "" && !strings.HasPrefix(g.Upstream, "https://") && !strings.HasPrefix(g.Upstream, "ssh://") {
		return false
	}
	common, ok := g.read(g.Clone, "rev-parse", "--path-format=absolute", "--git-common-dir")
	g.common = physical(common)
	if !ok || g.common == "" || g.common == g.Mirror || g.localSource == g.Mirror || g.localSource == g.Clone {
		return false
	}
	format, ok := g.read(g.Clone, "rev-parse", "--show-object-format")
	if !ok {
		return false
	}
	switch format {
	case "sha1":
		g.width = 40
	case "sha256":
		g.width = 64
	default:
		return false
	}
	// Reject redirected locators before contacting the upstream or
	// materializing any locks. Check again in the critical section.
	if !g.intact(g.Mirror) || !g.matches(g.Mirror, "true", "rev-parse", "--is-bare-repository") ||
		!g.matches(g.Mirror, g.Upstream, "remote", "get-url", "--all", "origin") ||
		!g.matches(g.Clone, g.Clone, "rev-parse", "--show-toplevel") {
		return false
	}
	sym, ok := g.read(g.Mirror, "ls-remote", "--symref", "--", g.Upstream, "HEAD")
	if !ok || !strings.HasPrefix(sym, "ref: refs/heads/") {
		return false
	}
	g.branch, _, ok = strings.Cut(strings.TrimPrefix(sym, "ref: "), "\tHEAD\n")
	return ok && g.matches(g.Mirror, "", "check-ref-format", g.branch)
}

func (g repositoryPair) advertised() string {
	out, ok := g.read(g.Mirror, "ls-remote", "--symref", "--", g.Upstream, "HEAD", g.branch)
	lines := strings.Split(out, "\n")
	if !ok || len(lines) != 3 || lines[0] != "ref: "+g.branch+"\tHEAD" {
		return ""
	}
	tip := strings.TrimSuffix(lines[1], "\tHEAD")
	if !daemonproto.ValidReconcileCommit(tip) || len(tip) != g.width || lines[1] != tip+"\tHEAD" || lines[2] != tip+"\t"+g.branch {
		return ""
	}
	return tip
}

func absent(path string) bool {
	_, err := os.Lstat(path)
	return errors.Is(err, os.ErrNotExist)
}

func (g repositoryPair) intact(dir string) bool {
	meta, ok := g.read(dir, "rev-parse", "--path-format=absolute", "--is-shallow-repository", "--git-path", "info/grafts", "--git-path", "objects", "--show-object-format", "--git-common-dir")
	fields := strings.Split(meta, "\n")
	if !ok || len(fields) != 5 || fields[0] != "false" || !filepath.IsAbs(fields[1]) || !absent(fields[1]) || !filepath.IsAbs(fields[2]) {
		return false
	}
	if (g.width == 40 && fields[3] != "sha1") || (g.width == 64 && fields[3] != "sha256") {
		return false
	}
	common := physical(fields[4])
	if common == "" || dir == g.Clone && common != g.common || dir == g.Mirror && common != dir {
		return false
	}
	cfg, ok := g.read(dir, "config", "--includes", "--name-only", "--list")
	if !ok {
		return false
	}
	for _, key := range strings.Split(strings.ToLower(cfg), "\n") {
		if key == "extensions.partialclone" || strings.HasSuffix(key, ".promisor") ||
			strings.HasSuffix(key, ".partialclonefilter") || strings.HasSuffix(key, ".insteadof") {
			return false
		}
	}
	packs, err := os.ReadDir(filepath.Join(fields[2], "pack"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false
	}
	for _, pack := range packs {
		if strings.HasSuffix(pack.Name(), ".promisor") {
			return false
		}
	}
	return absent(filepath.Join(fields[2], "info", "alternates")) && g.matches(dir, "", "for-each-ref", "--format=%(refname)", "refs/replace/")
}

func (g repositoryPair) safe() bool {
	if !g.intact(g.Clone) || !g.intact(g.Mirror) || g.localSource != "" && !g.intact(g.localSource) {
		return false
	}
	origin, ok := g.read(g.Clone, "remote", "get-url", "--all", "origin")
	if !ok || localPath(origin) != g.Mirror || !g.matches(g.Mirror, g.Upstream, "remote", "get-url", "--all", "origin") {
		return false
	}
	gitDir, ok := g.read(g.Clone, "rev-parse", "--absolute-git-dir")
	if !ok || !filepath.IsAbs(gitDir) {
		return false
	}
	for _, marker := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-merge", "rebase-apply", "sequencer", "BISECT_START"} {
		if !absent(filepath.Join(gitDir, marker)) {
			return false
		}
	}
	return g.matches(g.Mirror, "true", "rev-parse", "--is-bare-repository") &&
		g.matches(g.Clone, g.Clone, "rev-parse", "--show-toplevel") &&
		g.matches(g.Mirror, g.branch, "symbolic-ref", "HEAD") && g.matches(g.Clone, g.branch, "symbolic-ref", "HEAD") &&
		g.matches(g.Clone, "", "status", "--porcelain=v1", "--untracked-files=normal", "--ignore-submodules=none")
}

func (g repositoryPair) agree(tip string) bool {
	return g.safe() && g.advertised() == tip &&
		g.matches(g.Mirror, tip, "rev-parse", "--verify", g.branch) &&
		g.matches(g.Clone, tip, "rev-parse", "--verify", "HEAD")
}
