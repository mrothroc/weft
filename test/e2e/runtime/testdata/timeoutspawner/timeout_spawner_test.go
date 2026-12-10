//go:build unix

// Package timeoutspawner is a purpose-built inner package for the outer reap
// test in test/e2e/runtime/daemon_timeout_reap_test.go. It is under testdata/ so
// `go test ./...` and `go vet ./...` never build it on their own (Go's tooling
// ignores testdata directories); the outer test drives it explicitly with
// `go test -timeout=<few seconds>`, so the package DIES ON TIMEOUT.
//
// Its shape mirrors the wb16 orphan: TestMain runs through e2eutil.RunTests
// (which owns the per-run daemon registry), a test starts a daemon in its OWN
// process group via e2eutil.StartInProcessGroup, and that daemon forks a
// grandchild into a SECOND, fresh process group (the escaped case core/execproc
// creates for engine children). Both pids are written to files the outer test
// reads. Then the test BLOCKS so the package timeout is the only terminator —
// exactly the kill that skips t.Cleanup.
//
// Everything is Go, never a shell string: the daemon and grandchild are this
// same test binary re-invoked with -test.run selecting a mode test, so their
// process groups are set with SysProcAttr and there is no command composition to
// inject into.
package timeoutspawner

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestMain(m *testing.M) {
	// The daemon and grandchild re-execs set WEFT_E2E_SPAWNER_REEXEC: they only need to
	// record a pid and block, so they skip RunTests' host build and registry.
	if os.Getenv("WEFT_E2E_SPAWNER_REEXEC") != "" {
		os.Exit(m.Run())
	}
	e2eutil.RunTests(m)
}

func pidsFileOrSkip(t *testing.T) (string, string) {
	t.Helper()
	pidsFile := os.Getenv("WEFT_E2E_SPAWNER_PIDS_FILE")
	if pidsFile == "" {
		t.Skip("not driven by the outer reap test")
	}
	return pidsFile, os.Getenv("WEFT_E2E_SPAWNER_MARKER")
}

func reExec(args ...string) *exec.Cmd {
	return exec.Command(os.Args[0], args...) // #nosec G204 G702 -- own test binary, fixed args.
}

// TestSpawnsDaemonAndBlock is driven by the outer test. It starts the daemon in
// its own process group (recorded by StartInProcessGroup), waits for the daemon
// and its escaped grandchild to record their pids, then BLOCKS so the package
// timeout is the only terminator.
func TestSpawnsDaemonAndBlock(t *testing.T) {
	pidsFile, marker := pidsFileOrSkip(t)

	daemon := reExec("-test.run=TestDaemonMode")
	daemon.Env = append(os.Environ(),
		"WEFT_E2E_SPAWNER_REEXEC=1",
		"WEFT_E2E_SPAWNER_MARKER="+marker,
		"WEFT_E2E_SPAWNER_PIDS_FILE="+pidsFile,
	)
	cmd := daemon
	if _, _, err := e2eutil.StartInProcessGroup(cmd); err != nil {
		t.Fatalf("start daemon: %v", err)
	}

	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(pidsFile + ".grandchild"); err == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if _, err := os.Stat(pidsFile + ".grandchild"); err != nil {
		t.Fatalf("the escaped grandchild never recorded its pid: %v", err)
	}

	blockForever()
}

// TestDaemonMode is the daemon: it records its own pid, forks a grandchild into
// a FRESH process group (SysProcAttr Setpgid — the escaped-group case), and
// blocks. It is reachable only through TestSpawnsDaemonAndBlock's -test.run.
func TestDaemonMode(t *testing.T) {
	pidsFile, marker := pidsFileOrSkip(t)

	if err := os.WriteFile(pidsFile+".daemon", []byte(fmt.Sprintf("%d", os.Getpid())), 0o644); err != nil {
		t.Fatal(err)
	}

	grandchild := reExec("-test.run=TestEscapeGrandchild")
	grandchild.Env = append(os.Environ(),
		"WEFT_E2E_SPAWNER_REEXEC=1",
		"WEFT_E2E_SPAWNER_MARKER="+marker,
		"WEFT_E2E_SPAWNER_PIDS_FILE="+pidsFile,
	)
	grandchild.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := grandchild.Start(); err != nil {
		t.Fatalf("start grandchild: %v", err)
	}
	blockForever()
}

// TestEscapeGrandchild is the daemon's grandchild. It runs in the fresh process
// group the daemon set, records its pid, and blocks. Reachable only through the
// daemon's -test.run.
func TestEscapeGrandchild(t *testing.T) {
	pidsFile, _ := pidsFileOrSkip(t)
	if err := os.WriteFile(pidsFile+".grandchild", []byte(fmt.Sprintf("%d", os.Getpid())), 0o644); err != nil {
		t.Fatal(err)
	}
	blockForever()
}

// blockForever parks the goroutine so only an external kill ends the process.
// A bare `select {}` is wrong here: with no other runnable goroutine and no
// timer, Go's runtime deadlock detector fires ("all goroutines are asleep") and
// the process exits on its own — which would make the reap test pass without the
// watchdog ever running. A slow ticker keeps the runtime satisfied.
func blockForever() {
	for {
		time.Sleep(time.Hour)
	}
}
