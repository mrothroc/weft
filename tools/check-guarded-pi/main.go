//go:build unix

package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

func main() {
	if len(os.Args) == 3 && os.Args[1] == "--inside-run" {
		os.Exit(insideRun(context.Background(), os.Args[2]))
	}
	output := flag.String("output-dir", "", "private directory for sanitized baseline.json (default: new temp directory)")
	repo := flag.String("repo", ".", "repository/worktree whose binaries must never run with real HOME")
	host := flag.String("host", "", "absolute installed weft host override (default: resolve weft from PATH)")
	flag.Parse()
	o := options{OptIn: os.Getenv("WEFT_PI_LOCAL_PROBE") == "1", Model: os.Getenv("WEFT_PI_LOCAL_PROBE_MODEL"), Repo: *repo, Output: *output, Home: os.Getenv("HOME"), Host: *host}
	// Native launcher help is read by the operator before opting in; normal tests
	// and disabled invocations never start pi-work, even for --help.
	parent, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	ctx, cancel := context.WithTimeout(parent, 240*time.Second)
	v := runControl(ctx, o, liveControl)
	cancel()
	stop()
	os.Exit(emit(os.Stdout, v))
}

func saveJSON(path string, v any) error {
	// Used only for generated fixture data and the sanitized measurement record.
	b, err := marshalJSON(v)
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0600)
}
func findRepo(path string) (string, error) {
	root, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(root, "go.work")); err != nil {
		return "", fmt.Errorf("candidate checkout unavailable")
	}
	return root, nil
}
