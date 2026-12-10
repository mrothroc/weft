//go:build unix

// The fixture engine never contacts an agent service. The parent owns its
// socket barriers and records each state entry and committed result separately.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	if os.Getenv("UNIFIED_ENGINE_MODE") == "wedged" {
		signal.Ignore(syscall.SIGTERM, syscall.SIGINT)
	}
	for i := 1; i+1 < len(os.Args); i++ {
		if os.Args[i] == "-C" {
			if err := os.Chdir(os.Args[i+1]); err != nil {
				return err
			}
		}
	}
	prompt, err := io.ReadAll(os.Stdin)
	if err != nil {
		return err
	}
	state := ""
	for _, candidate := range []string{"working", "gate_check"} {
		if strings.Contains(string(prompt), "UNIFIED_STATE="+candidate) {
			if state != "" {
				return fmt.Errorf("multiple state markers in prompt")
			}
			state = candidate
		}
	}
	if state == "" {
		return fmt.Errorf("missing state marker in prompt: %s", prompt)
	}
	git := func(args ...string) (string, error) {
		cmd := exec.Command("git", args...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("git %v: %w: %s", args, err, out)
		}
		return strings.TrimSpace(string(out)), nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	branch, err := git("symbolic-ref", "HEAD")
	if err != nil {
		return err
	}
	base, err := git("rev-parse", "HEAD")
	if err != nil {
		return err
	}
	socket := os.Getenv("UNIFIED_ENGINE_SOCKET")
	if !filepath.IsAbs(socket) {
		return fmt.Errorf("engine socket must be an absolute Unix socket path")
	}
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	reader := bufio.NewReader(conn)
	observe := func(phase, head string) error {
		message := map[string]any{"phase": phase, "state": state, "pid": os.Getpid(), "cwd": cwd, "branch": branch, "base": base, "head": head, "argv": os.Args[1:], "prompt": string(prompt)}
		if err := json.NewEncoder(conn).Encode(message); err != nil {
			return err
		}
		_, err := reader.ReadString('\n')
		return err
	}
	if err := observe("entered", ""); err != nil {
		return err
	}
	if err := os.WriteFile("state-"+state+".txt", []byte(state+" completed\n"), 0600); err != nil {
		return err
	}
	if _, err := git("add", "state-"+state+".txt"); err != nil {
		return err
	}
	if _, err := git("-c", "maintenance.auto=false", "-c", "commit.gpgsign=false", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", state+" completed"); err != nil {
		return err
	}
	head, err := git("rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if os.Getenv("UNIFIED_ENGINE_MODE") == "wedged" {
		if err := os.WriteFile("wedged-dirty.txt", []byte("retained uncommitted work\n"), 0600); err != nil {
			return err
		}
	}
	if err := observe("committed", head); err != nil {
		return err
	}
	session := "unified-" + strings.TrimPrefix(branch, "refs/heads/") + "-" + state
	for i, arg := range os.Args[1:] {
		if arg == "resume" && i+2 < len(os.Args) {
			session = os.Args[i+2]
		}
	}
	if _, err := os.Stdout.Write(e2eutil.NativeCodexSessionStream(session, "", state+" complete")); err != nil {
		return err
	}
	return nil
}
