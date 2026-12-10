package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"wefthq.dev/weft/core/execproc"
)

type gitCommand func(...string) (string, bool)

func seedRepo(repo string, engine enginePreflight, disabled []string, git gitCommand) (string, bool) {
	weftDir := filepath.Join(repo, ".weft")
	if err := os.Mkdir(weftDir, 0700); err != nil {
		return "", false
	}
	config := "execution_timeout: " + strconv.Quote(*engine.Configuration.Timeout) + "\n" +
		"executors:\n  - name: " + engine.Engine + "\n    adapter: " + engine.Engine +
		"\n    max_concurrent: 1\n    model: " + strconv.Quote(*engine.Configuration.Model) +
		"\n    binary_path: " + strconv.Quote(*engine.Binary.Path) + "\n"
	plugins, err := json.Marshal(map[string][]string{"plugins_disabled": disabled})
	if err != nil {
		return "", false
	}
	for path, body := range map[string]string{
		".weft/daemon.yaml": config,
		".weft/config.json": string(plugins),
		proofFile:           proofBase,
		".gitignore":        ".weft/\n",
	} {
		if err := os.WriteFile(filepath.Join(repo, path), []byte(body), 0600); err != nil {
			return "", false
		}
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", "--template="},
		{"config", "user.name", "Foreground proof"},
		{"config", "user.email", "proof@example.invalid"},
		{"config", "commit.gpgsign", "false"},
		{"config", "maintenance.auto", "false"},
		{"add", "--", proofFile, ".gitignore"},
		{"commit", "-qm", "Seed foreground proof"},
	} {
		if _, ok := git(args...); !ok {
			return "", false
		}
	}
	base, ok := git("rev-parse", "HEAD")
	return strings.TrimSpace(base), ok
}

func verifyGitResult(base string, result *resultRef, git gitCommand) (string, bool) {
	if result == nil || result.Base != base || result.Head == base {
		return "", false
	}
	for _, witness := range []struct {
		args []string
		want string
	}{
		{[]string{"rev-parse", "--verify", result.Ref + "^{commit}"}, result.Head + "\n"},
		{[]string{"rev-parse", "--verify", "HEAD"}, base + "\n"},
		{[]string{"merge-base", "--is-ancestor", base, result.Head}, ""},
		{[]string{"status", "--porcelain"}, ""},
		{[]string{"remote"}, ""},
		{[]string{"diff", "--name-only", base, result.Head}, proofFile + "\n"},
		{[]string{"diff", "--summary", base, result.Head}, ""},
		{[]string{"show", base + ":" + proofFile}, proofBase},
		{[]string{"show", result.Head + ":" + proofFile}, proofDone},
	} {
		actual, ok := git(witness.args...)
		if !ok || actual != witness.want {
			return "", false
		}
	}
	patch, ok := git("diff", "--no-ext-diff", "--no-textconv", base, result.Head, "--", proofFile)
	return patch, ok && patch != ""
}

func poolAbsent(ctx context.Context, weft, repo string, env []string) bool {
	ps, err := exec.LookPath("ps")
	if err != nil {
		return false
	}
	result := command(ctx, repo, env, probeBudget, ps, "-axo", "pid=,args=")
	if result.Class != execproc.Success || result.Err != nil || result.StdoutTruncated {
		return false
	}
	self := strconv.Itoa(os.Getpid())
	foundSelf := false
	for row := range strings.SplitSeq(result.Stdout, "\n") {
		fields := strings.Fields(row)
		if len(fields) < 2 {
			continue
		}
		foundSelf = foundSelf || fields[0] == self
		argv := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(row), fields[0]))
		if args, ok := strings.CutPrefix(argv, weft+" "); ok {
			if poolArgs(strings.Fields(args)) {
				return false
			}
		} else if filepath.Base(fields[1]) == "weft" && poolArgs(fields[2:]) {
			return false
		}
	}
	return foundSelf
}

// poolArgs reports whether a weft argv starts a queue consumer. Only
// `weft worker start` drains a task queue (it hosts the scheduler too); other
// worker subcommands such as register, list or liveness are short-lived
// metadata calls and must not block a proof on a shared host.
func poolArgs(args []string) bool {
	positional := make([]string, 0, 2)
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") {
			continue
		}
		positional = append(positional, arg)
		if len(positional) == 2 {
			break
		}
	}
	return len(positional) == 2 && positional[0] == "worker" && positional[1] == "start"
}

func runtimeWitness(root, repo string) bool {
	for _, path := range []string{
		filepath.Join(root, "runtime", "maintenance"),
		filepath.Join(root, "authority"),
		filepath.Join(repo, ".weft"),
	} {
		entries, err := os.ReadDir(path)
		if err != nil || len(entries) == 0 {
			return false
		}
	}
	info, err := os.Stat(filepath.Join(repo, ".weft", "daemon.db"))
	return err == nil && info.Mode().IsRegular()
}

type foregroundCapture struct {
	output   bytes.Buffer
	overflow bool
}

func (c *foregroundCapture) Write(p []byte) (int, error) {
	const max = 1 << 20
	room := min(max-c.output.Len(), len(p))
	_, _ = c.output.Write(p[:room])
	c.overflow = c.overflow || room < len(p)
	return len(p), nil
}

func foregroundCommand(ctx context.Context, repo string, env []string, timeout time.Duration, weft string, args []string) (string, int, bool) {
	// The configured daemon timeout owns engine expiry. The outer deadline
	// only limits a wedged proof process and asks Weft to drain first.
	ctx, cancel := context.WithTimeout(ctx, timeout+time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, weft, args...)
	cmd.Dir, cmd.Env = repo, env
	var capture foregroundCapture
	cmd.Stdout, cmd.Stderr = &capture, io.Discard
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 15 * time.Second
	err := cmd.Run()
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		return "", 0, false
	}
	code := cmd.ProcessState.ExitCode()
	if code < 0 || (ctx.Err() != nil && code != 130) {
		return "", 0, false
	}
	if capture.overflow {
		return "", code, true
	}
	return capture.output.String(), code, true
}
