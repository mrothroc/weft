//go:build darwin || linux

package processtest

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/enrollmenttest"
)

// Keep the SQLite recovery locks owned by the competing classifier until the
// creator has performed its locked recheck. Pipes determine the interleaving.
func TestAdhocEnrollConcurrentWALRecovery(t *testing.T) {
	cliartifact.ParallelProcessParent(t)
	testAdhocEnrollmentBootstrapRaces(t)
	testAdhocEnrollmentOwnerWindows(t)
	binary := buildEnrollmentWALOverlay(t)
	t.Run("base_pending_return", func(t *testing.T) {
		f, cfg := pendingWALProofFixture(t, binary, true)
		probe := enrollmenttest.StartBarrier(t, f,
			enrollmenttest.WALFault{Protocol: enrollmenttest.WALRecovery, Role: enrollmenttest.WALPending},
			"enrollment-wal-proof", "pending", cfg.Path)
		expectWALProof(t, probe, 'P')
	})
	for _, tc := range []struct {
		name, panicText string
		mode            enrollmenttest.WALMode
	}{
		{"initialize", "healthy fallback entered initialize", enrollmenttest.WALHealthyInitializeProof},
		{"namespace", "pair-present namespace queried SQLite before O", enrollmenttest.WALNamespaceDirect},
		{"vdbe", "healthy fallback executed logical write", enrollmenttest.WALHealthy},
	} {
		t.Run("proof_"+tc.name, func(t *testing.T) {
			f := enrollmenttest.NewFixture(t)
			f.Setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
			child := enrollmenttest.StartBarrier(t, f,
				enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: tc.mode, Role: enrollmenttest.WALLoser},
				"enrollment-wal-proof", tc.name, filepath.Join(f.Root, "proof.db"))
			err := child.Cmd.Wait()
			if err == nil || !bytes.Contains(child.Diag.Bytes(), []byte("panic: "+tc.panicText)) {
				t.Fatalf("WAL %s proof did not panic at its guard: %v %s", tc.name, err, child.Diag.Bytes())
			}
		})
	}
	t.Run("unselected_fault_is_inert", func(t *testing.T) {
		f := newEnrollmentFixtureExplicit(t)
		f.seed(t)
		want := f.enroll(t)
		f.setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
		trace := filepath.Join(t.TempDir(), "unselected")
		counter, fdTrace := trace+".counter", trace+".fd"
		cmd := enrollmentChildExplicit(t, f.inputs, "enroll-cli", "adhoc", "enroll", "--root", f.root, "--json")
		enrollmenttest.ApplyWALFault(t, cmd, enrollmenttest.WALFault{})
		cmd.Env = append(cmd.Env, "GO_WEFT_BOOT_MODE=dispatch_recovery", "GO_WEFT_BOOT_ROLE=dispatch",
			"GO_WEFT_GUARD_CONCURRENT=1", "GO_WEFT_ENROLL_CAUSE_TRACE="+trace,
			"GO_WEFT_ENROLL_COUNTER_TRACE="+counter, "GO_WEFT_GUARD_CAPTURE_TRACE="+fdTrace,
			"GO_WEFT_GUARD_DB="+filepath.Join(f.root, ".weft", "daemon.db"))
		var out, diag bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &diag
		err := cmd.Run()
		got := enrollmentResultFromOutput(t, f.root, out.Bytes(), diag.Bytes(), err)
		if got != want {
			t.Fatalf("unselected WAL changed enrollment: got %+v, want %+v", got, want)
		}
		for _, path := range []string{trace, counter, fdTrace} {
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("unselected WAL produced trace %s: %v", path, err)
			}
		}
	})
	f := newEnrollmentFixtureExplicit(t)
	f.setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
	causePaths := map[enrollmenttest.WALRole]string{}
	t.Run("driver_barrier_control", func(t *testing.T) { assertEnrollmentWALDriverBarrierExplicit(t, f.inputs) })
	start := func(role enrollmenttest.WALRole) (*exec.Cmd, *os.File, *os.File, *bytes.Buffer, *bytes.Buffer) {
		t.Helper()
		ready, readyChild, e := os.Pipe()
		if e != nil {
			t.Fatal(e)
		}
		releaseChild, release, e := os.Pipe()
		if e != nil {
			t.Fatal(e)
		}
		cmd := enrollmentChildExplicit(t, f.inputs, "enroll-cli", "adhoc", "enroll", "--root", f.root, "--json")
		causePaths[role] = filepath.Join(t.TempDir(), "cause")
		cmd.ExtraFiles = []*os.File{readyChild, releaseChild}
		enrollmenttest.ApplyWALFault(t, cmd, enrollmenttest.WALFault{Protocol: enrollmenttest.WALRecovery, Role: role, CauseTrace: causePaths[role]})
		out, diag := new(bytes.Buffer), new(bytes.Buffer)
		cmd.Stdout, cmd.Stderr = out, diag
		if e = cmd.Start(); e != nil {
			t.Fatal(e)
		}
		for _, file := range []*os.File{readyChild, releaseChild} {
			if e = file.Close(); e != nil {
				t.Fatal(e)
			}
		}
		t.Cleanup(func() {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			for _, file := range []*os.File{ready, release} {
				if e := file.Close(); e != nil {
					t.Error(e)
				}
			}
		})
		if e = ready.SetReadDeadline(time.Now().Add(20 * time.Second)); e != nil {
			t.Fatal(e)
		}
		return cmd, ready, release, out, diag
	}
	// A child that exits without signalling reads as stage 0, so each stage
	// check reports the missing barrier rather than a bare EOF.
	read := func(file *os.File) byte {
		t.Helper()
		var b [1]byte
		if _, e := io.ReadFull(file, b[:]); e != nil {
			if errors.Is(e, io.EOF) {
				return 0
			}
			t.Fatal(e)
		}
		return b[0]
	}
	release := func(file *os.File) {
		t.Helper()
		if _, e := file.Write([]byte{1}); e != nil {
			t.Fatal(e)
		}
	}

	creator, creatorReady, creatorRelease, creatorOut, creatorDiag := start(enrollmenttest.WALCreator)
	if stage := read(creatorReady); stage != 'D' {
		t.Fatalf("creator stage %q", stage)
	}
	assertEnrollmentDirectoryAllocatedBeforeLockExplicit(t, f.inputs)
	reader, readerReady, readerRelease, readerOut, readerDiag := start(enrollmenttest.WALReader)
	stage := read(readerReady)
	if stage != 'R' && stage != 'C' && stage != 'U' {
		t.Fatalf("reader stage %q", stage)
	}
	t.Logf("competing classifier stage: %c (R=recovery locked, C=classified, U=native owner wait)", stage)
	release(creatorRelease)
	creatorErr := creator.Wait()
	if stage == 'R' {
		release(readerRelease)
	}
	for {
		var event [1]byte
		_, err := io.ReadFull(readerReady, event[:])
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if event[0] == 'R' {
			release(readerRelease)
		} else if event[0] != 'U' && event[0] != 'C' {
			t.Fatalf("unexpected contender stage %q", event[0])
		}
	}
	readerErr := reader.Wait()
	if creatorErr != nil {
		t.Fatalf("creator failed while competing classifier stage=%c: err=%v stdout=%q stderr=%q; reader err=%v stdout=%q stderr=%q", stage, creatorErr, creatorOut, creatorDiag, readerErr, readerOut, readerDiag)
	}
	if readerErr != nil {
		t.Fatalf("live contender did not converge: %v %s", readerErr, readerDiag.Bytes())
	}
	if !bytes.Equal(creatorOut.Bytes(), readerOut.Bytes()) {
		t.Fatal("concurrent enrollment returned different identities")
	}

	t.Run("classified_control", func(t *testing.T) {
		reader, ready, _, out, diag := start(enrollmenttest.WALClassified)
		if stage := read(ready); stage != 'C' {
			t.Fatalf("classified control stage %q", stage)
		}
		if err := reader.Wait(); err != nil {
			t.Fatalf("classified control failed: %v %s", err, diag)
		}
		if !bytes.Equal(creatorOut.Bytes(), out.Bytes()) {
			t.Fatal("classified control changed issuer identity")
		}
	})
	t.Run("live_creator_before_lock", func(t *testing.T) {
		// Suppress only the driver's R barrier for this role; the real reader
		// still classifies the pending receipt before the continuity lock exists.
		f = newEnrollmentFixtureExplicit(t)
		f.setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
		creator, ready, releaseCreator, creatorOut, diag := start(enrollmenttest.WALCreator)
		if stage := read(ready); stage != 'D' {
			t.Fatalf("pending control creator stage %q", stage)
		}
		assertEnrollmentDirectoryAllocatedBeforeLockExplicit(t, f.inputs)
		reader, ready, _, out, readerDiag := start(enrollmenttest.WALPending)
		if stage := read(ready); stage != 'U' {
			t.Fatalf("pending control reader stage %q", stage)
		}
		release(releaseCreator)
		creatorErr := creator.Wait()
		err := reader.Wait()
		creatorCause, _ := os.ReadFile(causePaths[enrollmenttest.WALCreator])
		readerCause, _ := os.ReadFile(causePaths[enrollmenttest.WALPending])
		results := []enrollmentConcurrentResult{{out: creatorOut.Bytes(), diag: diag.Bytes(), cause: creatorCause, err: creatorErr}, {out: out.Bytes(), diag: readerDiag.Bytes(), cause: readerCause, err: err}}
		if _, e := checkConcurrentEnrollmentOutcome(results); e != nil {
			t.Fatalf("live creator before continuity lock violates AC 5: %v; creator stage=D err=%v cause=%s; reader stage=U err=%v cause=%s", e, creatorErr, creatorCause, err, readerCause)
		}
		if !bytes.Equal(creatorOut.Bytes(), out.Bytes()) {
			t.Fatal("live creator and reader returned different issuer identities")
		}

	})
}

// The concurrent creator keeps a reader attached and can legitimately produce
// C without reconstructing the index. Separately prove the injected driver
// barrier runs during real recovery, so losing that overlay cannot go green.
