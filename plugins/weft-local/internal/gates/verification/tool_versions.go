package verification

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecache"
)

type toolProbe struct {
	arg            string
	version, reply *regexp.Regexp
}

func (p toolProbe) validVersion(token string) bool {
	return len(token) <= 32 && p.version.MatchString(token)
}

var toolProbes = map[string]toolProbe{
	"go":   {"version", regexp.MustCompile(`^go[0-9]+\.[0-9]+\.[0-9]+$`), regexp.MustCompile(`^go version (\S+) [a-z0-9]+/[a-z0-9]+$`)},
	"make": {"--version", regexp.MustCompile(`^[0-9]+\.[0-9]+(\.[0-9]+)?$`), regexp.MustCompile(`^[a-zA-Z]+ (?i:make) (\S+)$`)},
}

type resolvedTools map[string]string

func (tools resolvedTools) binary(name string) string {
	if path := tools[name]; path != "" {
		return path
	}
	return name
}

func (e *Environment) check(ctx context.Context, root string, env []string, cache gatecache.Paths) (resolvedTools, error) {
	if e == nil {
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	values := make(map[string]string)
	for _, entry := range env {
		name, value, _ := strings.Cut(entry, "=")
		values[name] = value
	}
	for _, name := range e.Required {
		if strings.TrimSpace(values[name]) == "" {
			return nil, &EnvironmentError{Kind: "missing_env", Item: name}
		}
	}
	paths := resolvedTools{}
	budget, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	for _, name := range slices.Sorted(maps.Keys(e.Tools)) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		path, err := resolveTool(root, values["PATH"], name)
		if err != nil {
			logToolRefusal(ctx, name, err)
			return nil, err
		}
		version, err := probeVersion(budget, name, path, values["PATH"], cache)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			logToolRefusal(ctx, name, err)
			return nil, err
		}
		if version != e.Tools[name] {
			return nil, &EnvironmentError{Kind: "tool_version_mismatch", Item: name}
		}
		paths[name] = path
	}
	return paths, nil
}

// toolUnverifiable builds the refusal shared by every check, carrying the fixed
// reason code that names the check.
func toolUnverifiable(name, code string) *EnvironmentError {
	return &EnvironmentError{Kind: toolUnverifiableKind, Item: name, Code: code}
}

// logToolRefusal emits the gate's log line for a tool refusal. It carries the
// tool name and the fixed reason code only; no path, stderr or tool output
// rides because the same refusal is also rendered into the violation.
func logToolRefusal(ctx context.Context, name string, err error) {
	var failure *EnvironmentError
	if errors.As(err, &failure) && failure.Kind == toolUnverifiableKind {
		slog.WarnContext(ctx, "verification tool unverifiable", "tool", name, "reason", failure.Code)
	}
}

// A shadowing file is authoritative even if it cannot be executed safely.
func resolveTool(root, search, name string) (string, error) {
	workspace, err := filepath.Abs(root)
	if err != nil {
		return "", toolUnverifiable(name, resolveReasonWorkspaceUnresolvable)
	}
	workspace, err = filepath.EvalSymlinks(workspace)
	if err != nil {
		return "", toolUnverifiable(name, resolveReasonWorkspaceUnresolvable)
	}
	outside := func(path string) bool {
		rel, err := filepath.Rel(workspace, path)
		return err == nil && !filepath.IsLocal(rel)
	}
	// Probes inherit the entire search path, including entries after the hit.
	dirs := filepath.SplitList(search)
	for _, dir := range dirs {
		if !filepath.IsAbs(dir) || slices.Contains(strings.Split(dir, string(filepath.Separator)), "..") {
			return "", toolUnverifiable(name, resolveReasonSearchPathUnsafe)
		}
	}
	for _, dir := range dirs {
		candidate := filepath.Join(dir, name)
		if _, err := os.Lstat(candidate); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return "", toolUnverifiable(name, resolveReasonLstatFailed)
		}
		realDir, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return "", toolUnverifiable(name, resolveReasonDirUnresolvable)
		}
		if !outside(realDir) {
			return "", toolUnverifiable(name, resolveReasonDirInsideWorkspace)
		}
		path, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			return "", toolUnverifiable(name, resolveReasonTargetUnresolvable)
		}
		if !outside(path) {
			return "", toolUnverifiable(name, resolveReasonTargetInsideWorkspace)
		}
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			return "", toolUnverifiable(name, resolveReasonNotExecutable)
		}
		return path, nil
	}
	return "", &EnvironmentError{Kind: "missing_tool", Item: name}
}

func probeVersion(ctx context.Context, name, path, search string, cache gatecache.Paths) (string, error) {
	probe := toolProbes[name]
	env := []string{"PATH=" + search, "LANG=C", "LC_ALL=C"}
	if name == "go" {
		env = cache.Apply(env, "/")
		env = append(env, "GOENV=off", "GOWORK=off", "GOTOOLCHAIN=path", "GOPROXY=off", "GOSUMDB=off")
	}
	raw := runChecked(ctx, execproc.Spec{Binary: path, Args: []string{probe.arg}, Dir: "/", Env: env, ReplaceEnv: true, Timeout: 2 * time.Second, WaitDelay: execproc.CLIWaitDelay, MaxCaptureBytes: 4096})
	var observation *execproc.ProcessObservationError
	var launch *execproc.StartFailureError
	// An observed start failure has proof when the executable itself failed
	// to launch. Without proof the observer or launch authority failed.
	observed := execproc.HasProcessObserver(ctx) || execproc.HasProcessEvidenceCollector(ctx)
	if errors.As(raw.Err, &observation) || (observed && raw.Class == execproc.StartError && !errors.As(raw.Err, &launch)) {
		return "", raw.Err
	}
	switch {
	case ctx.Err() != nil:
		return "", toolUnverifiable(name, probeReasonContextEnded)
	case raw.Class == execproc.Timeout:
		return "", toolUnverifiable(name, probeReasonTimeout)
	case raw.Class == execproc.ExitError:
		return "", toolUnverifiable(name, probeReasonExitStatus)
	case raw.Class != execproc.Success || raw.Err != nil:
		return "", toolUnverifiable(name, probeReasonFailed)
	case raw.StdoutTruncated || raw.StderrTruncated:
		return "", toolUnverifiable(name, probeReasonTruncated)
	case raw.Stderr != "":
		return "", toolUnverifiable(name, probeReasonStderr)
	}
	line := strings.TrimSuffix(raw.Stdout, "\n")
	if name == "make" {
		line, _, _ = strings.Cut(line, "\n")
	}
	match := probe.reply.FindStringSubmatch(line)
	if match == nil || !probe.validVersion(match[1]) {
		return "", toolUnverifiable(name, probeReasonUnparseable)
	}
	return match[1], nil
}
