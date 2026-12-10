//go:build unix

package processtest

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
	"wefthq.dev/weft/internal/testutil/enrollmenttest"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func assertEnrollmentDirectoryAllocatedBeforeLockExplicit(t *testing.T, inputs fixtureInputs) {
	t.Helper()
	parent := inputs.Getenv(runtimepath.AuthorityEnv)
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || !entries[0].IsDir() {
		t.Fatalf("expected one allocated issuer directory before continuity acquisition: %v", entries)
	}
	files, err := os.ReadDir(filepath.Join(parent, entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 0 {
		t.Fatalf("continuity acquisition or publication preceded directory-allocation probe: %v", files)
	}
}

func assertEnrollmentWALDriverBarrierExplicit(t *testing.T, inputs fixtureInputs) {
	f := newEnrollmentFixtureExplicit(t, inputs)
	cfg := f.seed(t)
	writer := enrollmentChildExplicit(t, f.inputs, "enroll-wal-writer", f.root)
	ready, err := writer.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	input, err := writer.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close() }()
	var writerDiag bytes.Buffer
	writer.Stderr = &writerDiag
	if err := writer.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Process.Kill(); _ = writer.Wait() })
	var snapshot json.RawMessage
	if err := json.NewDecoder(ready).Decode(&snapshot); err != nil {
		t.Fatalf("WAL writer readiness: %v: %s", err, &writerDiag)
	}
	if err := writer.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = writer.Wait() // Deliberate crash retains the committed WAL.
	dir, err := os.OpenRoot(filepath.Dir(cfg.Path))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	if err := dir.Remove(filepath.Base(cfg.Path) + "-shm"); err != nil {
		t.Fatal(err)
	}
	readerReady, readyChild, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	releaseChild, readerRelease, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	reader := enrollmentChildExplicit(t, f.inputs, "enroll-cli", "adhoc", "enroll", "--root", f.root, "--json")
	reader.ExtraFiles = []*os.File{readyChild, releaseChild}
	enrollmenttest.ApplyWALFault(t, reader, enrollmenttest.WALFault{Protocol: enrollmenttest.WALRecovery, Role: enrollmenttest.WALReader})
	var readerOut, readerDiag bytes.Buffer
	reader.Stdout, reader.Stderr = &readerOut, &readerDiag
	if err := reader.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = reader.Process.Kill()
		_ = reader.Wait()
		_ = readerReady.Close()
		_ = readerRelease.Close()
	})
	if err := readyChild.Close(); err != nil {
		t.Fatal(err)
	}
	if err := releaseChild.Close(); err != nil {
		t.Fatal(err)
	}
	if err := readerReady.SetReadDeadline(time.Now().Add(20 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var stage [1]byte
	if _, err := io.ReadFull(readerReady, stage[:]); err != nil {
		t.Fatalf("SQLite recovery barrier missing: %v", err)
	}
	if stage[0] != 'R' {
		t.Fatalf("SQLite recovery barrier missing: stage %q, want R", stage[0])
	}
	t.Log("injected SQLite recovery barrier hit: R")
	if _, err := readerRelease.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	if err := reader.Wait(); err != nil {
		t.Fatalf("recovered WAL reader: %v stdout=%s stderr=%s", err, &readerOut, &readerDiag)
	}
}
