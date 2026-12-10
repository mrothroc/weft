//go:build unix

package enrollmentlock

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func journal(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "daemon.db")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := Provision(path); err != nil {
		t.Fatal(err)
	}
	return path
}
func TestProvisionAndIdentity(t *testing.T) {
	path := journal(t)
	before, err := os.Stat(filepath.Join(filepath.Dir(path), Name(path)))
	if err != nil {
		t.Fatal(err)
	}
	if err = Provision(path); err != nil {
		t.Fatal(err)
	}
	lease, err := Acquire(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	after, err := os.Stat(filepath.Join(filepath.Dir(path), Name(path)))
	if err != nil || !os.SameFile(before, after) {
		t.Fatal("provision replaced inode", err)
	}
	anchor := filepath.Join(filepath.Dir(path), Name(path)+".anchor")
	if err = os.Remove(anchor); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(anchor, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(lease.CheckOwner(), ErrIntegrity) {
		t.Fatal("replaced anchor validated")
	}
	if _, err = Acquire(t.Context(), path); !errors.Is(err, ErrIntegrity) {
		t.Fatal("replaced anchor acquired", err)
	}
}
func TestMissingOwnerNeverCreates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Acquire(t.Context(), path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(filepath.Dir(path), Name(path))); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("observer created lock", err)
	}
}
func TestNativeOwnerProcess(t *testing.T) {
	path := os.Getenv("GO_ENROLL_NATIVE_OWNER")
	if path == "" {
		return
	}
	//nolint:gosec // G703: the re-exec path comes from this test's private temporary journal fixture.
	f, err := os.OpenFile(filepath.Join(filepath.Dir(path), Name(path)), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := f.Close(); err != nil {
			t.Error("close native owner descriptor:", err)
		}
	}()
	if err = unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stdout.Write([]byte{'L'}); err != nil {
		t.Fatal(err)
	}
	if _, err = io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatal(err)
	}
}
func externalOwner(t *testing.T, path string) (*exec.Cmd, io.Closer) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), self, "-test.run=^TestNativeOwnerProcess$")
	cmd.Env = append(os.Environ(), "GO_ENROLL_NATIVE_OWNER="+path)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() })
	var b [1]byte
	if _, err = io.ReadFull(out, b[:]); err != nil || b[0] != 'L' {
		t.Fatal("native owner not ready", err)
	}
	return cmd, in
}
func TestNativeWaitCancellationAndDeath(t *testing.T) {
	path := journal(t)
	child, _ := externalOwner(t, path)
	for range 3 {
		ctx, cancel := context.WithCancel(t.Context())
		waiting := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			lease, err := acquire(ctx, path, func() { close(waiting) })
			if lease != nil {
				lease.Close()
				done <- errors.New("canceled waiter acquired authority")
				return
			}
			done <- err
		}()
		<-waiting
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		owners.Lock()
		e := owners.entries[path]
		if e == nil || e.refs != 0 || e.acquired {
			owners.Unlock()
			t.Fatal("residual waiter lost or duplicated")
		}
		owners.Unlock()
	}
	owners.Lock()
	entry := owners.entries[path]
	if len(owners.entries) != 1 {
		owners.Unlock()
		t.Fatal("more than one residual waiter")
	}
	owners.Unlock()
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = child.Wait()
	<-entry.ready
	owners.Lock()
	_, retained := owners.entries[path]
	owners.Unlock()
	if retained {
		t.Fatal("canceled residual waiter was not retired")
	}
	lease, err := Acquire(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	lease.Close()
}
func TestQueuedOwnershipIsExclusive(t *testing.T) {
	path := journal(t)
	first, err := Acquire(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	waiting := make(chan struct{})
	done := make(chan *Lease, 1)
	go func() {
		lease, err := acquire(t.Context(), path, func() { close(waiting) })
		if err != nil {
			t.Error(err)
		}
		done <- lease
	}()
	<-waiting
	select {
	case <-done:
		t.Fatal("shared native descriptor lent two owners")
	default:
	}
	first.Close()
	second := <-done
	if second == nil {
		t.Fatal("queued owner missing")
	}
	second.Close()
}

func TestOwnerBeforeDatabaseGenesis(t *testing.T) {
	for _, state := range []string{"absent", "file-only", "complete", "anchor-only"} {
		t.Run(state, func(t *testing.T) {
			directory, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(directory, "daemon.db")
			if state == "file-only" {
				if err = os.WriteFile(filepath.Join(directory, Name(path)), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if state == "anchor-only" {
				if err = os.WriteFile(filepath.Join(directory, Name(path)+".anchor"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if state == "complete" {
				if err = Provision(path); err != nil {
					t.Fatal(err)
				}
			}
			err = Provision(path)
			if state == "anchor-only" {
				if !errors.Is(err, ErrIntegrity) {
					t.Fatalf("unsafe pair accepted: %v", err)
				}
				if _, err = os.Lstat(filepath.Join(directory, Name(path))); !os.IsNotExist(err) {
					t.Fatalf("created competing inode: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			lease, err := Acquire(t.Context(), path)
			if err != nil {
				t.Fatal(err)
			}
			defer lease.Close()
			if err = lease.CheckOwner(); err != nil {
				t.Fatal(err)
			}
			if _, err = os.Lstat(path); !os.IsNotExist(err) {
				t.Fatal("native ownership created database", err)
			}
			if err = lease.Sync(); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(path, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if err = lease.BindJournal(); err != nil {
				t.Fatal(err)
			}
			if err = os.Rename(path, path+".old"); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(path, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if !errors.Is(lease.CheckOwner(), ErrIntegrity) {
				t.Fatal("replacement database accepted")
			}
		})
	}
}

func TestPreDatabaseWaitCancellation(t *testing.T) {
	directory, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "daemon.db")
	if err = Provision(path); err != nil {
		t.Fatal(err)
	}
	child, _ := externalOwner(t, path)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	waiting := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		lease, err := acquire(ctx, path, func() { close(waiting) })
		if lease != nil {
			lease.Close()
		}
		done <- err
	}()
	<-waiting
	cancel()
	if err = <-done; !errors.Is(err, context.Canceled) {
		t.Fatal("wait did not withdraw", err)
	}
	owners.Lock()
	entry := owners.entries[path]
	retained := entry != nil && entry.refs == 0 && entry.files.journal == nil
	owners.Unlock()
	if !retained {
		t.Fatal("pre-database cancellation did not retain one namespace-only native waiter")
	}
	if _, err = os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("canceled native waiter opened or created database", err)
	}
	if err = child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = child.Wait()
	lease, err := Acquire(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	lease.Close()
	owners.Lock()
	remaining := len(owners.entries)
	owners.Unlock()
	if remaining != 0 {
		t.Fatal("residual waiter did not retire", remaining)
	}
}

func TestProvisionUsesStoreSidecars(t *testing.T) {
	for _, basename := range []string{"daemon.db", "alternate.db"} {
		t.Run(basename, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), basename)
			if err := Provision(path); err != nil {
				t.Fatal(err)
			}
			entries, err := os.ReadDir(filepath.Dir(path))
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 2 {
				t.Fatalf("genesis controls created %d files, want lock and anchor", len(entries))
			}
			for _, entry := range entries {
				matched, err := filepath.Match("*.db*", entry.Name())
				if err != nil || !matched {
					t.Fatalf("owner control %q escapes the store-sidecar ignore: match=%v err=%v", entry.Name(), matched, err)
				}
				if !strings.HasPrefix(entry.Name(), basename+"-") {
					t.Fatalf("owner control %q is not derived from its store %q", entry.Name(), basename)
				}
			}
		})
	}
}

func TestProvisionPreservesSQLiteSidecars(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if err := os.WriteFile(path+suffix, []byte(suffix), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := Provision(path); err != nil {
		t.Fatal(err)
	}
	if err := CheckExisting(path); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		got, err := os.ReadFile(path + suffix)
		if err != nil || string(got) != suffix {
			t.Fatalf("owner controls changed SQLite sidecar %q: data=%q err=%v", suffix, got, err)
		}
	}
}
