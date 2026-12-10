//go:build unix

package cliartifact

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func runR15Group(t *testing.T, binary string, args, env []string, limit time.Duration) (string, error) {
	t.Helper()
	cmd := exec.Command(binary, args...)
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatalf("BLOCKED: bounded start: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(limit)
	defer timer.Stop()
	var err error
	select {
	case err = <-done:
	case <-timer.C:
		err = os.ErrDeadlineExceeded
	}
	killErr := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if errors.Is(err, os.ErrDeadlineExceeded) {
		<-done
	}
	if killErr != nil && !errors.Is(killErr, syscall.ESRCH) {
		t.Fatalf("BLOCKED: bounded group kill: %v", killErr)
	}
	return out.String(), err
}

func testR15Acquisition(t *testing.T) {
	checkShimGroupKill(t)
	probe := sharedArtifact(t, "./internal/cli/processtest", []string{"test", "-c"}, map[string][]byte{"internal/cli/processtest/r15_actual_fixture_test.go": []byte(r15ProcessProbe)}, nil)
	for _, name := range []string{"serial", "explicit", "publication", "builder", "telemetry"} {
		t.Run(name, func(t *testing.T) {
			env := replaceEnv(os.Environ(), "GO_WEFT_R15_SCENARIO", name)
			out, err := runR15Group(t, probe, []string{"-test.run=^TestR15ActualGoHelpers$"}, env, 180*time.Second)
			if err != nil {
				t.Fatalf("actual helper %s: %v\n%s", name, err, out)
			}
		})
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"artifact", "relative", "shim", "tools", "owned"} {
		t.Run(name, func(t *testing.T) {
			out, err := runR15Group(t, self, []string{"-test.run=^TestCLIArtifactDriverBuildMode$"}, replaceEnv(os.Environ(), "GO_WEFT_R15_CHILD", name), 180*time.Second)
			if err != nil {
				t.Fatalf("support helper %s: %v\n%s", name, err, out)
			}
		})
	}
}

func testR15Child(t *testing.T, name string) {
	// Resolve/build fixtures before altering PATH, then exercise the actual
	// helper after TestMain's composition snapshot.
	if name == "shim" {
		_ = sharedArtifact(t, "./tools/cli-test-build-context", []string{"build"}, nil, nil)
	}
	dir := t.TempDir()
	marker := filepath.Join(dir, "poison")
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte("#!/bin/sh\nprintf poison > '"+marker+"'\nexit 93\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(realGoEnv, "")
	switch name {
	case "artifact":
		_ = sharedArtifact(t, "./plugins/weft-local/testdata/execution-credential", []string{"build"}, nil, nil)
	case "relative":
		TestArtifactRelativeCommandDirectory(t)
	case "shim":
		_ = newShimProbeFixture(t)
	case "tools":
		f := newToolInputFixture(t)
		if _, err := f.capture(t); err != nil {
			t.Fatal(err)
		}
	case "owned":
		testOwnedPaths(t)
	default:
		t.Fatal("unlisted support scenario")
	}
	if raw, err := os.ReadFile(marker); err == nil || !os.IsNotExist(err) {
		t.Fatalf("poison Go executed: %s %v", strings.TrimSpace(string(raw)), err)
	}
}
