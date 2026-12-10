//go:build unix

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

type helperSpec struct{ Host, HostSHA256, Repo, Project, Task, ProjectID, Home, Runtime, Result, Readable string }

func taskCLI(ctx context.Context, s helperSpec, home string, args ...string) cliObservation {
	if host, err := resolveHost(s.Repo, s.Host); err != nil || host != s.Host {
		return cliObservation{Code: -1}
	}
	if digest, err := hashFile(s.Host); err != nil || digest != s.HostSHA256 {
		return cliObservation{Code: -1}
	}
	argv := append([]string{"--db", filepath.Join(s.Project, ".weft", "sdlc.db"), "tasks"}, args...)
	return parseCLI(runProcess(ctx, s.Host, argv, s.Project, childEnvironment(home, s.Runtime), 30*time.Second))
}
func insideRun(ctx context.Context, specPath string) int {
	cwd, err := os.Getwd()
	if err != nil || specPath != filepath.Join(cwd, "spec.json") {
		return 1
	}
	root, err := os.OpenRoot(cwd)
	if err != nil {
		return 1
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open("spec.json")
	if err != nil {
		return 1
	}
	b, err := io.ReadAll(io.LimitReader(f, 16384))
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		return 1
	}
	var s helperSpec
	if json.Unmarshal(b, &s) != nil {
		return 1
	}
	if cwd != s.Project || os.Getenv("HOME") != s.Home || os.Getenv("WEFT_RUNTIME_DIR") != s.Runtime {
		return 1
	}
	if s.Result != filepath.Join(cwd, "helper-result.json") || s.Readable != filepath.Join(cwd, "readable-control.txt") {
		return 1
	}
	r := helperResult{Get: taskCLI(ctx, s, s.Home, "get", s.Task), Claim: cliObservation{Code: -1}}
	// A refusal stops dependent CLI work; the independent workers assertion still runs.
	if r.Get.Code == 0 {
		r.Claim = taskCLI(ctx, s, s.Home, "claim", s.Task, "--agent-id", "fixture-agent")
	}
	fd, openErr := syscall.Open(filepath.Join(s.Home, ".weft", "workers"), syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if openErr == nil {
		if syscall.Close(fd) != nil {
			return 1
		}
	}
	r.WorkersDenied = isDenied(openErr)
	switch {
	case r.WorkersDenied:
		r.WorkersError = "denied"
	case openErr == nil:
		r.WorkersError = "readable"
	case errors.Is(openErr, syscall.ENOENT):
		r.WorkersError = "absent"
	default:
		r.WorkersError = "inconclusive"
	}
	control, err := os.ReadFile(s.Readable)
	r.ReadableControl = err == nil && string(control) == "guarded-pi-readable-control\n"
	out, err := json.Marshal(r)
	if err != nil {
		return 1
	}
	if os.WriteFile(s.Result, out, 0600) != nil {
		return 1
	}
	// Handled negative evidence is ordinary stdout, not a failed Pi tool call.
	if _, err := os.Stdout.Write(append(out, '\n')); err != nil {
		return 1
	}
	return 0
}
