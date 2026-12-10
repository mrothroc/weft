//go:build unix

package executor

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"wefthq.dev/weft/core/execproc"
)

// The selected subprocess speaks only over its fixture-owned control socket.
// Stderr is the inherited descriptor under observation, never a control channel.
func init() {
	if os.Getenv("EFFECT_NATIVE_HOOK") == "1" {
		os.Exit(effectNativeReferenceHook())
	}
	if os.Getenv("EFFECT_NATIVE_SHIM") == "1" && filepath.Base(os.Args[0]) == "git" {
		os.Exit(effectNativeForward())
	}
	if role := os.Getenv("EFFECT_CAPTURE_FIXTURE"); role != "" {
		os.Exit(effectCaptureFixture(role))
	}
}

type effectNativeFailure struct {
	Root                                  string
	Subcommand, ArgvClass, Status, Stderr string
	Args                                  []string
	ExitCode                              *int
	Complete, Truncated                   bool
	WithheldReason                        string
}

func effectNativeForward() int {
	git := filepath.Clean(os.Getenv("EFFECT_NATIVE_GIT"))
	if !filepath.IsAbs(git) {
		return 99
	}
	// The shim must transparently forward every native Git operand without a shell.
	cmd := exec.Command(git, os.Args[1:]...) // #nosec G702 -- admitted fixture-selected Git executable; transparent argv forwarding is the measurement contract.
	cmd.Stdin, cmd.Stdout = os.Stdin, os.Stdout
	capture := execproc.NewCapture(64<<10, os.Stderr)
	cmd.Stderr = capture
	err := cmd.Run()
	root, rootErr := os.Getwd()
	if rootErr == nil {
		// Native fixtures contain no transport credentials. Only explicitly
		// owned fixture paths are rendered here; host policy is tested at the
		// real publication boundary in the storage companion tests.
		ctx := WithDiagnosticSanitizer(context.Background(), func(original string) string {
			var roots []string
			if json.Unmarshal([]byte(os.Getenv("EFFECT_NATIVE_ROOTS")), &roots) != nil {
				return "<native diagnostic withheld>"
			}
			for _, root := range roots {
				original = strings.ReplaceAll(original, root, "<path>")
			}
			return original
		})
		var facts *GitObservationError
		if errors.As(effectCommandFailure(ctx, cmd, capture, err, false), &facts) {
			record := effectNativeFailure{Root: effectNativeRootKey(root), Subcommand: facts.Subcommand, ArgvClass: facts.ArgvClass, Status: facts.Status, Args: facts.Args, ExitCode: facts.ExitCode, Stderr: facts.Stderr, Complete: facts.StderrComplete, Truncated: facts.StderrTruncated, WithheldReason: facts.StderrWithheldReason}
			data, marshalErr := json.Marshal(record)
			if marshalErr == nil {
				path := os.Getenv("EFFECT_NATIVE_FAILURES")
				files, rootErr := os.OpenRoot(filepath.Dir(path))
				if rootErr == nil {
					defer func() { _ = files.Close() }() // Root close is cleanup; recording remains best-effort.
					f, openErr := files.OpenFile(filepath.Base(path), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
					if openErr == nil {
						_, _ = f.Write(append(data, '\n'))
						_ = f.Close()
					}
				}
			}
		}
	}
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() >= 0 {
		return exit.ExitCode()
	}
	return 99
}

func effectNativeRootKey(root string) string {
	if canonical, err := filepath.EvalSymlinks(root); err == nil {
		root = canonical
	}
	return effectDigest(root)
}

func effectNativeReferenceHook() int {
	if len(os.Args) < 2 || os.Args[len(os.Args)-1] != "prepared" {
		return 0
	}
	input, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	if err != nil {
		return 91
	}
	head := false
	for _, line := range strings.Split(string(input), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 3 && (fields[2] == "HEAD" || strings.HasSuffix(fields[2], "/HEAD")) {
			head = true
		}
	}
	if !head {
		return 0
	}
	path := os.Getenv("EFFECT_NATIVE_ONCE")
	files, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return 92
	}
	defer func() { _ = files.Close() }() // Root close is cleanup; marker creation is checked below.
	marker, err := files.OpenFile(filepath.Base(path), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if os.IsExist(err) {
		return 0
	}
	if err != nil {
		return 92
	}
	_ = marker.Close()
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Net: "unix", Name: filepath.Clean(os.Getenv("EFFECT_NATIVE_SOCKET"))})
	if err != nil {
		return 93
	}
	defer func() { _ = conn.Close() }() // Best-effort fixture cleanup after protocol completion.
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	if _, err := fmt.Fprintln(conn, "prepared HEAD"); err != nil {
		return 94
	}
	reader := bufio.NewReader(conn)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return 94
		}
		switch line {
		case "echo\n":
			if _, err := fmt.Fprintln(conn, "held HEAD"); err != nil {
				return 94
			}
		case "release\n":
			return 0
		default:
			return 94
		}
	}
}

func effectCaptureFixture(role string) int {
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Net: "unix", Name: filepath.Clean(os.Getenv("EFFECT_CAPTURE_SOCKET"))})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 91
	}
	defer func() { _ = conn.Close() }() // Best-effort fixture cleanup after protocol completion.
	reader := bufio.NewReader(conn)
	group, err := syscall.Getpgid(0)
	if err != nil {
		return 92
	}
	birth, err := exec.Command("ps", "-p", fmt.Sprint(os.Getpid()), "-o", "lstart=").Output()
	if err != nil {
		if _, err := fmt.Fprintf(conn, "probe-error %v\n", err); err != nil {
			return 93
		}
		return 93
	}
	receipt := fmt.Sprintf("%s %d %d %s", role, os.Getpid(), group, strings.TrimSpace(string(birth)))
	if role == "parent" {
		// The descendant must not inherit the parent's death-notification fd.
		syscall.CloseOnExec(3)
		binary, err := os.Executable()
		if err != nil {
			return 94
		}
		holder := exec.Command(binary)
		holder.Env = append(os.Environ(), "EFFECT_CAPTURE_FIXTURE=holder")
		holder.Stdout = io.Discard
		holder.Stderr = os.Stderr
		if err := holder.Start(); err != nil {
			return 94
		}
		fmt.Fprintln(os.Stderr, "unregistered-causal-prefix")
	}
	if _, err := fmt.Fprintln(conn, receipt); err != nil {
		return 95
	}
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return 95
		}
		switch strings.TrimSpace(line) {
		case "echo":
			if _, err := fmt.Fprintln(conn, receipt); err != nil {
				return 95
			}
		case "close":
			_ = os.Stderr.Close()
			if _, err := fmt.Fprintln(conn, "closed"); err != nil {
				return 95
			}
		case "exit":
			return 23
		}
	}
}
