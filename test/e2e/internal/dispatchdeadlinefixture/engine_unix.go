//go:build unix

package dispatchdeadlinefixture

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

type EngineWitness struct {
	PID, PGID                 int
	Args                      []string
	CWD, Prompt, Head, Branch string
}

func checkEngineArgs(args []string, cwd, host, runtimeRoot, tempDir string) error {
	caches, err := executortest.ManagedCodexCaches(runtimeRoot, tempDir)
	if err != nil {
		return err
	}
	docs, err := executortest.CodexDocsOnlyMCPOverrideArgs(host)
	if err != nil {
		return err
	}
	prefix := []string{"exec", "-c", `approval_policy="never"`, "-c", `sandbox_mode="workspace-write"`, "-m", "deadline-fixture-model", "-C", cwd, "-c"}
	suffix := append(docs, caches.OverrideArgs()...)
	suffix = append(suffix, "--json", "-")
	grant := len(prefix)
	if len(args) != grant+1+len(suffix) || !slices.Equal(args[:grant], prefix) || !slices.Equal(args[grant+1:], suffix) {
		return fmt.Errorf("unexpected codex fixture arguments: %q", args)
	}
	encoded, ok := strings.CutPrefix(args[grant], "sandbox_workspace_write.writable_roots=")
	var roots []string
	if !ok || json.Unmarshal([]byte(encoded), &roots) != nil || len(roots) < 4 || !slices.Equal(roots[len(roots)-4:], caches.WritableRoots(nil)) {
		return fmt.Errorf("invalid managed writable roots: %q; expected cache leaves %q and %q", args[grant], caches.GoBuild, caches.Lint)
	}
	return nil
}

func RunEngine() error {
	if slices.Equal(os.Args[1:], []string{"--version"}) {
		_, err := fmt.Fprintln(os.Stdout, "codex-cli 0.172.0")
		return err
	}
	// The adhoc foreground path probes `codex login status` before any effect;
	// answer it without enrolling or recording a fixture turn.
	if slices.Equal(os.Args[1:], []string{"login", "status"}) {
		return nil
	}
	c, err := commandConfig()
	if err != nil {
		return err
	}
	if err := EnrollSelf(c, "engine"); err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	args := os.Args[1:]
	if err := checkEngineArgs(args, cwd, c.Host, c.RuntimeRoot, os.Getenv("TMPDIR")); err != nil {
		return err
	}
	prompt, err := io.ReadAll(io.LimitReader(os.Stdin, 8<<20))
	if err != nil || len(prompt) == 0 {
		return fmt.Errorf("missing quest prompt: %v", err)
	}
	group, err := syscall.Getpgid(0)
	if err != nil {
		return err
	}
	witness := EngineWitness{PID: os.Getpid(), PGID: group, Args: args, CWD: cwd, Prompt: string(prompt)}
	writeWitness := func() error {
		raw, err := json.Marshal(witness)
		if err != nil {
			return err
		}
		return os.WriteFile(c.EngineWitness, raw, 0600)
	}
	if err := writeWitness(); err != nil {
		return err
	}
	if err := Record(c.Log, Event{Kind: "engine_started", Detail: cwd}); err != nil {
		return err
	}
	control, err := OpenControl(c.EngineControl, true, nil)
	if err != nil {
		return err
	}
	defer control.Close()
	// This barrier separates reserve/activate admission from actual execution.
	if err := ServeControl(ctx, control, func(_ context.Context, command Message) (any, error) {
		switch command.Op {
		case "ready":
			return map[string]bool{"ready": true}, nil
		case "stop":
			return nil, nil
		default:
			return nil, fmt.Errorf("unknown engine command %q", command.Op)
		}
	}); err != nil {
		return err
	}
	if err := os.WriteFile("deadline-result.txt", []byte("deadline fixture committed result\n"), 0600); err != nil {
		return err
	}
	git := func(args ...string) (text string, runErr error) {
		call, stop := context.WithTimeout(ctx, 15*time.Second)
		defer stop()
		cmd := gitCommand(args...)
		cmd.Dir = cwd
		var output bytes.Buffer
		cmd.Stdout, cmd.Stderr = &output, &output
		child, err := startInherited(c, cmd, "engine_git")
		if err != nil {
			return "", err
		}
		defer func() { runErr = errors.Join(runErr, child.Stop()) }()
		if err := Join(call, child); err != nil {
			return "", fmt.Errorf("git %v: %w: %s", args, err, output.String())
		}
		return strings.TrimSpace(output.String()), nil
	}
	if _, err := git("add", "--", "deadline-result.txt"); err != nil {
		return err
	}
	if _, err := git("-c", "user.name=Deadline Fixture", "-c", "user.email=deadline@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "deadline fixture result"); err != nil {
		return err
	}
	if witness.Head, err = git("rev-parse", "HEAD"); err != nil {
		return err
	}
	if witness.Branch, err = git("symbolic-ref", "--short", "HEAD"); err != nil {
		return err
	}
	if status, err := git("status", "--porcelain"); err != nil || status != "" {
		return fmt.Errorf("fixture result is not clean: %q %v", status, err)
	}
	if err := writeWitness(); err != nil {
		return err
	}
	if err := Record(c.Log, Event{Kind: "engine_completed", Detail: witness.Head}); err != nil {
		return err
	}
	_, err = os.Stdout.Write(e2eutil.NativeCodexSessionStream("deadline-fixture-session", "deadline-fixture-model", "deadline fixture committed result"))
	return err
}
