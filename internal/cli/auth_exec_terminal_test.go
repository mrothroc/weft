//go:build darwin || linux

package cli

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"golang.org/x/sys/unix"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/plugin"
)

const authTerminalProgram = `sleep 30 & worker=$!; printf '%s %s\n' "$$" "$worker" > tty-child-pids; printf ready > tty-ready; IFS= read -r line; test ! -t 0 || exit 17; printf 'input:%s\n' "$line"; kill "$worker"; wait "$worker" 2>/dev/null; exit 0`

func TestAuthExecTerminalWrapper(t *testing.T) {
	mode := os.Getenv("WEFT_TEST_TERMINAL_MODE")
	if mode == "" {
		return
	}
	flags, err := unix.FcntlInt(os.Stdin.Fd(), unix.F_GETFL, 0)
	if err != nil {
		t.Fatal(err)
	}
	command := newAuthExecCommand(func(context.Context, coreplugin.ExecutionCredentialRequest) (coreplugin.ExecutionCredentialResponse, error) {
		return coreplugin.ExecutionCredentialResponse{Version: 1, ScopeID: "scope", SubjectID: "subject", Token: executionCredentialCanary, ExpiresAt: time.Now().UTC().Add(time.Hour)}, nil
	}, newInvocation().inputs)
	command.SetIn(os.Stdin)
	command.SetOut(os.Stdout)
	command.SetErr(os.Stderr)
	program := authTerminalProgram
	if mode == "exit" {
		program = "exit 0"
	}
	command.SetArgs([]string{"--scope-id", "scope", "--subject-id", "subject", "--", "/bin/sh", "-c", program})
	err = command.Execute()
	if mode == "interrupt" || mode == "terminate" {
		var pe *plugin.ProtocolError
		if !errors.As(err, &pe) || pe.Code != "CANCELLED" {
			t.Fatal("terminal cancellation not reported")
		}
	} else if err != nil {
		t.Fatal(err)
	}
	after, err := unix.FcntlInt(os.Stdin.Fd(), unix.F_GETFL, 0)
	if err != nil || (after^flags)&(unix.O_NONBLOCK|unix.O_APPEND|unix.O_ASYNC|unix.O_ACCMODE) != 0 {
		t.Fatalf("borrowed stdin flags changed: before=%#x after=%#x err=%v", flags, after, err)
	}
	stacks := make([]byte, 1<<20)
	deadline := time.Now().Add(time.Second)
	for bytes.Contains(stacks[:runtime.Stack(stacks, true)], []byte("copyExecutionCredentialInput")) {
		if time.Now().After(deadline) {
			t.Fatal("terminal input goroutine survived command")
		}
		runtime.Gosched()
	}
	state, err := os.OpenRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = state.Close() }()
	marker, err := state.OpenFile("tty-returned", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := marker.Close(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil || line != "wrapper-input\n" {
		t.Fatal("wrapper terminal input was not restored")
	}
	if _, err := fmt.Fprintln(os.Stdout, "wrapper-input-restored"); err != nil {
		t.Fatal(err)
	}
}

func TestAuthExecRedirectedInput(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	setExecutionCredentialRuntime(t)
	for _, source := range []string{"reader", "pipe", "null"} {
		t.Run(source, func(t *testing.T) {
			command := newAuthExecCommand(func(context.Context, coreplugin.ExecutionCredentialRequest) (coreplugin.ExecutionCredentialResponse, error) {
				return coreplugin.ExecutionCredentialResponse{Version: 1, ScopeID: "scope", SubjectID: "subject", Token: executionCredentialCanary, ExpiresAt: time.Now().UTC().Add(time.Hour)}, nil
			}, newInvocation().inputs)
			expected := "redirected-input\n"
			switch source {
			case "reader":
				command.SetIn(strings.NewReader(expected))
			case "pipe":
				r, w, err := os.Pipe()
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = r.Close() }()
				if _, err := w.WriteString(expected); err != nil {
					t.Fatal(err)
				}
				if err := w.Close(); err != nil {
					t.Fatal(err)
				}
				command.SetIn(r)
			case "null":
				file, err := os.Open(os.DevNull)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = file.Close() }()
				command.SetIn(file)
				expected = ""
			}
			var stdout, stderr bytes.Buffer
			command.SetOut(&stdout)
			command.SetErr(&stderr)
			command.SetArgs([]string{"--scope-id", "scope", "--subject-id", "subject", "--", "/bin/cat"})
			if err := command.Execute(); err != nil {
				t.Fatal(err)
			}
			if stdout.String() != expected || stderr.Len() != 0 {
				t.Fatal("redirected stdin changed")
			}
		})
	}
}
