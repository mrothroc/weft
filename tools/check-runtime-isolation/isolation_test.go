//go:build darwin || linux

package isolation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func fixtureExitEvidence(want fixtureIdentity, live procidentity.Identity, probeErr error, census func() ([]execproc.ProcessIdentity, error)) (bool, error) {
	if errors.Is(probeErr, procidentity.ErrProcessGone) || errors.Is(probeErr, procidentity.ErrProcessExited) {
		return true, nil
	}
	if probeErr == nil {
		return !want.Identity.Matches(live), nil
	}
	if errors.Is(probeErr, procidentity.ErrProcessExiting) {
		return false, nil
	}
	// Linux zombies retain their PID but no longer have /proc/PID/exe.
	// This is terminal fixture evidence, not permission to prune a census row.
	rows, err := census()
	if err != nil {
		return false, errors.Join(probeErr, err)
	}
	for _, row := range rows {
		if row.PID == want.PID && row.Birth == timefmt.Format(want.Identity.StartedAt) && row.Zombie {
			return true, nil
		}
	}
	return false, probeErr
}

func TestFixtureExitEvidenceLinuxZombie(t *testing.T) {
	started := time.Unix(1700000000, 230000000)
	want := fixtureIdentity{PID: 42, Identity: procidentity.Identity{StartedAt: started, Exe: "/fixture"}}
	missingExe := &os.PathError{Op: "readlink", Path: "/proc/42/exe", Err: syscall.ENOENT}
	for _, scenario := range []string{"exact-zombie", "different-birth", "live-row", "wrong-pid", "unreadable-census"} {
		t.Run(scenario, func(t *testing.T) {
			stopped, err := fixtureExitEvidence(want, procidentity.Identity{}, missingExe, func() ([]execproc.ProcessIdentity, error) {
				if scenario == "unreadable-census" {
					return nil, os.ErrPermission
				}
				row := execproc.ProcessIdentity{PID: 42, Birth: timefmt.Format(started), Zombie: scenario != "live-row"}
				if scenario == "wrong-pid" {
					row.PID++
				}
				if scenario == "different-birth" {
					row.Birth = timefmt.Format(started.Add(10 * time.Millisecond))
				}
				return []execproc.ProcessIdentity{row}, nil
			})
			if scenario == "exact-zombie" {
				if err != nil || !stopped {
					t.Fatalf("kernel-proved zombie rejected: stopped=%v err=%v", stopped, err)
				}
			} else if err == nil || stopped {
				t.Fatalf("uncertain owner accepted as stopped: %v %v", stopped, err)
			}
		})
	}
}

func TestRuntimeIsolation(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Minute)
	if end, ok := t.Deadline(); ok {
		deadline = end.Add(-10 * time.Second)
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	cmd := exec.CommandContext(ctx, "python3", "-u", "-B", "test_check.py", "-v")
	moduleCache, err := exec.CommandContext(ctx, "go", "env", "GOMODCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}
	buildCache, err := exec.CommandContext(ctx, "go", "env", "GOCACHE").Output()
	if err != nil {
		t.Fatalf("go env GOCACHE failed: %v", err)
	}
	cachePath := strings.TrimSpace(string(buildCache))
	if cachePath == "" || cachePath == "off" {
		t.Fatalf("go env GOCACHE must resolve an enabled cache, got %q", cachePath)
	}
	cmd.Env = append(os.Environ(), "HOME="+t.TempDir(), "GOMODCACHE="+strings.TrimSpace(string(moduleCache)), "GOCACHE="+cachePath, "PYTHONDONTWRITEBYTECODE=1", "ISOLATION_FIXTURE_BIN="+binary)
	cmd.Stdout = testOutput{t}
	cmd.Stderr = testOutput{t}
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
}

type testOutput struct{ t *testing.T }

func (w testOutput) Write(data []byte) (int, error) {
	w.t.Log(strings.TrimSpace(string(data)))
	return len(data), nil
}

// TestOwnerFixture is an owned subprocess fixture, never a real dispatch.
func TestOwnerFixture(t *testing.T) {
	if os.Getenv("ISOLATION_OWNER_FIXTURE") != "1" {
		return
	}
	run := ownerFixture
	if os.Getenv("ISOLATION_FIXTURE_SIGNAL") != "" {
		run = stopOwnerFixture
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	os.Exit(0)
}

//nolint:gosec // Fixture paths are supplied by the parent inside its private synthetic HOME.
func ownerFixture() error {
	layout, err := runtimepath.Current()
	if err != nil {
		return err
	}
	relative := os.Getenv("ISOLATION_TARGET")
	path := filepath.Join(layout.Root, filepath.FromSlash(relative))
	control := os.Getenv("ISOLATION_CONTROL")
	kind := os.Getenv("ISOLATION_KIND")
	if kind == "" {
		kind = runtimepath.OwnerWorkspace
	}
	var registration *runtimepath.OwnerRegistration
	create := func() error {
		if kind == runtimepath.OwnerWorkspace {
			if err := os.MkdirAll(path, 0700); err != nil {
				return err
			}
		} else {
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				return err
			}
			if err := os.WriteFile(path, nil, 0600); err != nil {
				return err
			}
			if err := os.Link(path, path+".anchor"); err != nil {
				return err
			}
		}
		var err error
		registration, err = runtimepath.RegisterOwner(context.Background(), layout, runtimepath.OwnerTarget{Kind: kind, Path: relative})
		return err
	}
	write := func() error {
		destination := path
		if kind == runtimepath.OwnerWorkspace {
			destination = filepath.Join(path, "leak")
		}
		return os.WriteFile(destination, []byte("during command"), 0600)
	}
	if os.Getenv("ISOLATION_DEFER") != "1" {
		if err := create(); err != nil {
			return err
		}
	}
	identity, err := procidentity.Capture(context.Background(), os.Getpid())
	if err != nil {
		return err
	}
	ready, err := json.Marshal(fixtureIdentity{PID: os.Getpid(), Identity: identity})
	if err != nil {
		return err
	}
	if err := os.WriteFile(control+".ready-pending", ready, 0600); err != nil {
		return err
	}
	if err := os.Rename(control+".ready-pending", control+".ready"); err != nil {
		return err
	}
	if os.Getenv("ISOLATION_ONCE") == "1" {
		return write()
	}
	deadline := time.Now().Add(time.Minute)
	written, removed := false, false
	for time.Now().Before(deadline) {
		if _, err := os.Lstat(control + ".stop"); err == nil {
			return nil
		}
		if _, err := os.Lstat(control + ".write"); err == nil && !written {
			if registration == nil {
				if err := create(); err != nil {
					return err
				}
			}
			if err := write(); err != nil {
				return err
			}
			if err := os.WriteFile(control+".done", nil, 0600); err != nil {
				return err
			}
			written = true
		}
		if _, err := os.Lstat(control + ".remove"); err == nil && !removed {
			if err := os.RemoveAll(path); err != nil {
				return err
			}
			if kind == runtimepath.OwnerEffectLock {
				if err := os.Remove(path + ".anchor"); err != nil {
					return err
				}
			}
			if err := registration.Remove(); err != nil {
				return err
			}
			if err := os.WriteFile(control+".removed", nil, 0600); err != nil {
				return err
			}
			removed = true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return fmt.Errorf("fixture deadline exceeded")
}

type fixtureIdentity struct {
	PID      int                   `json:"pid"`
	Identity procidentity.Identity `json:"identity"`
}

// Signal only the identity and group created by this test's private fixture.
func stopOwnerFixture() error {
	var want fixtureIdentity
	if err := json.Unmarshal([]byte(os.Getenv("ISOLATION_FIXTURE_SIGNAL")), &want); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	census := func() ([]execproc.ProcessIdentity, error) {
		return (procidentity.ExecutionProbe{}).Census(ctx)
	}
	live, err := procidentity.Probe(want.PID)
	if stopped, evidenceErr := fixtureExitEvidence(want, live, err, census); stopped || evidenceErr != nil {
		return evidenceErr
	}
	if err == nil {
		if !want.Identity.Matches(live) {
			return nil
		}
		group, err := syscall.Getpgid(want.PID)
		if err != nil {
			return err
		}
		if want.PID <= 1 || group != want.PID || group == syscall.Getpgrp() {
			return errors.New("fixture group is not owned")
		}
		if err := syscall.Kill(-group, syscall.SIGTERM); err != nil && err != syscall.ESRCH {
			return err
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		current, err := procidentity.Probe(want.PID)
		if stopped, evidenceErr := fixtureExitEvidence(want, current, err, census); stopped || evidenceErr != nil {
			return evidenceErr
		}
		time.Sleep(5 * time.Millisecond)
	}
	return errors.New("fixture group did not exit")
}
