package main

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	hostplugin "wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/plugin/initdiag"
)

func TestWeftLocalMainChild(t *testing.T) {
	for _, arg := range os.Args {
		if arg == "weft-main-helper" {
			main()
			os.Exit(0)
		}
	}
}

func startSlowGitMain(t *testing.T) (*hostplugin.StdioTransport, string, string) {
	t.Helper()
	dir := t.TempDir()
	shim := t.TempDir()
	pid := filepath.Join(shim, "pid")
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
	prepared := filepath.Join(shim, "prepared")
	script := "#!/bin/sh\n[ \"${WEFT_HS_PREPARE:-}\" = 1 ] && { : > " + quote(prepared) + "; exit 0; }\necho $$ > " + quote(pid) + "\nexec /bin/sleep 30\n"
	if err := os.WriteFile(filepath.Join(shim, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	// Prepare the test-owned script before measuring the production lookup.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	warm := exec.CommandContext(ctx, filepath.Join(shim, "git"))
	warm.Env = append(os.Environ(), "WEFT_HS_PREPARE=1")
	if out, err := warm.CombinedOutput(); err != nil {
		t.Fatalf("Git shim preparation failed: %v %s", err, out)
	}
	if _, err := os.Stat(prepared); err != nil {
		t.Fatalf("Git shim preparation not reached: %v", err)
	}
	t.Cleanup(func() {
		b, err := os.ReadFile(pid)
		if err == nil {
			id, err := strconv.Atoi(strings.TrimSpace(string(b)))
			if err == nil {
				p, err := os.FindProcess(id)
				if err == nil {
					_ = p.Kill()
				}
			}
		}
	})
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tr := hostplugin.NewStdioTransportNamed(binary, "main-child", "-test.run=^TestWeftLocalMainChild$", "--", "weft-main-helper")
	tr.SetEnv("HOME", dir)
	tr.SetEnv("WEFT_PROJECT_ROOT", dir)
	tr.SetEnv("WEFT_DB", filepath.Join(dir, "unused.db"))
	tr.SetEnv("PATH", shim)
	if err := tr.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tr.Close() })
	return tr, pid, dir
}

func TestWeftLocalStartupSurvivesSlowGit(t *testing.T) {
	tr, pid, dir := startSlowGitMain(t)
	done := make(chan error, 1)
	go func() { _, err := hostplugin.Handshake(tr, slog.Default()); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("main handshake: %v", err)
		}
	case <-time.After(20 * time.Second):
		_ = tr.Close()
		<-done
		t.Fatal("Git init exceeded lookup bound")
	}
	deadline := time.Now().Add(15 * time.Second)
	for !strings.Contains(string(tr.Stderr()), "server.init_response_write") {
		if time.Now().After(deadline) {
			t.Fatal("real startup observer missing")
		}
		time.Sleep(time.Millisecond)
	}
	stderr := string(tr.Stderr())
	if !strings.Contains(stderr, " WARN ") || !strings.Contains(stderr, "git common-directory lookup timed out") {
		t.Fatalf("Git timeout WARN missing: %s", stderr)
	}
	c := initdiag.NewCollector(time.Now(), nil)
	for _, line := range strings.Split(stderr, "\n") {
		c.Observe(line)
	}
	if !strings.Contains(c.Snapshot().Timings, "plugin.git_common_dirs:") {
		t.Fatalf("real startup Git phase missing: %s", stderr)
	}
	if _, err := os.Stat(filepath.Join(dir, "unused.db")); !os.IsNotExist(err) {
		t.Fatalf("main init opened database: %v", err)
	}
	if _, err := os.Stat(pid); err != nil {
		t.Fatalf("hanging Git was not reached: %v", err)
	}
	t.Logf("GIT STDERR:\n%s", stderr)
}

func TestWeftLocalStartupTimeoutNamesGitPhase(t *testing.T) {
	tr, pid, _ := startSlowGitMain(t)
	deadline := time.Now().Add(15 * time.Second)
	for {
		if _, err := os.Stat(pid); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("hanging Git readiness missing")
		}
		time.Sleep(time.Millisecond)
	}
	var out bytes.Buffer
	_, err := hostplugin.ExchangeHandshake(tr, slog.New(slog.NewTextHandler(&out, nil)), 80*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "init_phase=plugin.git_common_dirs") || !strings.Contains(out.String(), "init_phase=plugin.git_common_dirs") {
		t.Fatalf("real startup timeout phase got %v want plugin.git_common_dirs: %s", err, out.String())
	}
	t.Log(out.String())
}
