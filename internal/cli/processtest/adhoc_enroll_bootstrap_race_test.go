//go:build darwin || linux

package processtest

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/enrollmenttest"
)

func testAdhocEnrollmentBootstrapRaces(t *testing.T) {
	binary := buildEnrollmentWALOverlay(t)
	t.Run("atomic_probe", func(t *testing.T) {
		cliartifact.ParallelProcess(t)
		f := newEnrollmentFixtureExplicit(t)
		f.setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
		creator := startEnrollmentBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALAtomic, Role: enrollmenttest.WALCreator})
		creator.expect(t, 'K')
		loser := startEnrollmentBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALAtomic, Role: enrollmenttest.WALLoser})
		loser.expect(t, 'P')
		t.Log("atomic: loser metadata count=0; release creator COMMIT before loser emptiness classification")
		creator.resume(t)
		ce := creator.cmd.Wait()
		t.Logf("atomic: creator finished err=%v", ce)
		loser.resume(t)
		for event := loser.event(t); event != 0; event = loser.event(t) {
			if event != 'E' && event != 'I' {
				t.Fatalf("unexpected atomic probe event %q", event)
			}
			t.Logf("atomic: acknowledge loser %c", event)
			loser.resume(t)
		}
		le := loser.cmd.Wait()
		t.Logf("atomic: loser finished err=%v cause=%s", le, loser.cause())
		enrollmentBothResults(t, f, creator, loser, ce, le)
	})
	for _, mode := range []string{"empty", "combined", "busy"} {
		t.Run(map[string]string{"empty": "read_before_commit", "combined": "combined_recovery_chain", "busy": "initial_probe_busy"}[mode], func(t *testing.T) {
			cliartifact.ParallelProcess(t)
			f := newEnrollmentFixtureExplicit(t)
			f.setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
			var counterTrace string
			if mode == "combined" {
				counterTrace = filepath.Join(t.TempDir(), "combined-counter-trace")
			}
			creator := startEnrollmentBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALMode(mode), Role: enrollmenttest.WALCreator})
			if mode == "busy" {
				creator.expect(t, 'W')
			} else {
				creator.expect(t, 'K')
			}
			loser := startEnrollmentBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALMode(mode), Role: enrollmenttest.WALLoser, CounterTrace: counterTrace})
			if mode == "busy" {
				loser.expect(t, 'B')
			} else {
				loser.expect(t, 'E')
				if mode == "combined" {
					creator.resume(t)
					creator.expect(t, 'A')
				}
				loser.resume(t)
			}
			// The qualified empty/busy probe must wait outside the initializer's
			// writer. The creator retains its attachment until this native wait.
			loser.expect(t, 'L')
			creator.resume(t)
			ce := creator.cmd.Wait()
			// Require the whole sequence, including pipe EOF. Combined recovery
			// occurs only after the creator closes its last WAL attachment and O;
			// it cannot overlap the creator's zero-wait reads.
			if mode == "combined" {
				loser.expect(t, 'R')
				loser.resume(t)
			}
			loser.expect(t, 'I')
			if mode != "busy" {
				loser.resume(t)
			}
			if mode == "combined" {
				loser.expect(t, 'J')
				loser.resume(t)
			}
			if mode == "busy" {
				loser.expect(t, 'F')
				loser.resume(t)
			}
			loser.expect(t, 0)
			le := loser.cmd.Wait()
			enrollmentBothResults(t, f, creator, loser, ce, le)
			if mode == "combined" {
				// The loser reaches the qualified initializer (adhoc_owner.go:158) on
				// the administrative path, so RetainEnrollmentReader never runs and
				// retained must be 0 at the writer start. The actual-use dispatch
				// path is the one that emits retained_released; see
				// TestAdhocDispatchRecoveryRace.
				samples := parseCounterTrace(t, counterTrace)
				writerStart, ok := samples["writer_start"]
				if !ok {
					t.Fatalf("combined loser did not sample the qualified writer start: %+v", samples)
				}
				if writerStart.tx != 0 {
					t.Fatalf("open read transaction at the qualified writer start: %+v", samples)
				}
				if writerStart.retained != 0 {
					t.Fatalf("retained reader live at the qualified writer start: %+v", samples)
				}
			}
		})
	}
	t.Run("foreign_writer_recheck", func(t *testing.T) {
		cliartifact.ParallelProcess(t)
		f := newEnrollmentFixtureExplicit(t)
		f.setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
		path := filepath.Join(f.root, ".weft", "daemon.db")
		if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
			t.Fatal(e)
		}
		db, e := sql.Open("sqlite", path)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = db.Exec("PRAGMA journal_mode=WAL"); e != nil {
			t.Fatal(e)
		}
		_ = db.Close()
		loser := startEnrollmentBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALForeign, Role: enrollmenttest.WALLoser})
		loser.expect(t, 'E')
		db, e = sql.Open("sqlite", path)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = db.Exec("CREATE TABLE foreign_state(value TEXT); INSERT INTO foreign_state VALUES('preserve')"); e != nil {
			t.Fatal(e)
		}
		_ = db.Close()
		loser.resume(t)
		stage := loser.event(t)
		if stage == 'I' {
			loser.resume(t)
			loser.expect(t, 'J')
			loser.resume(t)
		} else if stage != 0 {
			t.Fatalf("recheck stage %q", stage)
		}
		err := loser.cmd.Wait()
		enrollmentKind(t, loser.out.Bytes(), loser.diag.Bytes(), err, "adhoc_enrollment_recovery_required")
		db, e = sql.Open("sqlite", sqliteuri.File(path, "mode=ro&_pragma=query_only(1)"))
		if e != nil {
			t.Fatal(e)
		}
		defer func() {
			if err := db.Close(); err != nil {
				t.Errorf("close enrollment journal: %v", err)
			}
		}()
		var count int
		if e = db.QueryRow("SELECT count(*) FROM sqlite_master WHERE name='_dispatch_admission_meta'").Scan(&count); e != nil || count != 0 {
			t.Fatalf("foreign journal initialized: count=%d err=%v", count, e)
		}
	})
	t.Run("partial_writer_recheck", func(t *testing.T) {
		cliartifact.ParallelProcess(t)
		f := newEnrollmentFixtureExplicit(t)
		f.setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
		path := filepath.Join(f.root, ".weft", "daemon.db")
		if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
			t.Fatal(e)
		}
		db, e := sql.Open("sqlite", path)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = db.Exec("PRAGMA journal_mode=WAL"); e != nil {
			t.Fatal(e)
		}
		_ = db.Close()
		loser := startEnrollmentBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALForeign, Role: enrollmenttest.WALLoser})
		loser.expect(t, 'E')
		db, e = sql.Open("sqlite", path)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = db.Exec("CREATE TABLE _dispatch_admission_meta(key TEXT PRIMARY KEY,value TEXT); INSERT INTO _dispatch_admission_meta VALUES('schema_version','2')"); e != nil {
			t.Fatal(e)
		}
		_ = db.Close()
		before := enrollmentLogicalSnapshot(t, path)
		loser.resume(t)
		stage := loser.event(t)
		if stage != 'I' {
			err := loser.cmd.Wait()
			t.Fatalf("partial writer race must enter the fenced initializer after its empty probe: stage=%q err=%v stdout=%q stderr=%q cause=%q", stage, err, loser.out.Bytes(), loser.diag.Bytes(), loser.cause())
		}
		t.Log("partial: empty E observed; committed partial schema installed; release initializer I")
		loser.resume(t)
		loser.expect(t, 'J')
		t.Log("partial: SQL J (BEGIN IMMEDIATE and maintenance fence succeeded); release writer-time recheck")
		loser.resume(t)
		err := loser.cmd.Wait()
		enrollmentKind(t, loser.out.Bytes(), loser.diag.Bytes(), err, "adhoc_enrollment_recovery_required")
		if !reflect.DeepEqual(before, enrollmentLogicalSnapshot(t, path)) {
			t.Fatal("partial writer-time refusal changed committed schema or typed rows")
		}
		db, e = sql.Open("sqlite", sqliteuri.File(path, "mode=ro&_pragma=query_only(1)"))
		if e != nil {
			t.Fatal(e)
		}
		defer func() {
			if err := db.Close(); err != nil {
				t.Errorf("close enrollment journal: %v", err)
			}
		}()
		var count int
		if e = db.QueryRow("SELECT count(*) FROM sqlite_master WHERE name='_dispatch_admission_meta'").Scan(&count); e != nil || count != 1 {
			t.Fatalf("foreign journal initialized: count=%d err=%v", count, e)
		}
	})
	t.Run("preparation_busy_kind", func(t *testing.T) {
		cliartifact.ParallelProcess(t)
		f := newEnrollmentFixtureExplicit(t)
		path := filepath.Join(f.root, ".weft", "daemon.db")
		if e := admissionstore.New(path).Initialize(t.Context()); e != nil {
			t.Fatal(e)
		}
		f.setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
		a := startEnrollmentBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALPreparation, Role: enrollmenttest.WALCreator})
		a.expect(t, 'T')
		db, e := sql.Open("sqlite", path)
		if e != nil {
			t.Fatal(e)
		}
		defer func() {
			if err := db.Close(); err != nil {
				t.Errorf("close enrollment journal: %v", err)
			}
		}()
		if _, e = db.Exec("BEGIN IMMEDIATE"); e != nil {
			t.Fatal(e)
		}
		a.resume(t)
		ae := a.cmd.Wait()
		if _, e = db.Exec("ROLLBACK"); e != nil {
			t.Fatal(e)
		}
		_ = db.Close()
		enrollmentKind(t, a.out.Bytes(), a.diag.Bytes(), ae, "adhoc_enrollment_preparation_busy")
		b := startEnrollmentBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALPreparation, Role: enrollmenttest.WALLoser})
		b.expect(t, 'T')
		b.resume(t)
		be := b.cmd.Wait()
		if be != nil {
			t.Fatalf("fresh caller did not succeed after external writer released: %v %s", be, b.diag.Bytes())
		}
		_ = enrollmentResultFromOutput(t, f.root, b.out.Bytes(), b.diag.Bytes(), be)
		if !bytes.Contains(a.cause(), []byte("sqlite: 5")) {
			t.Fatalf("preparation barrier did not force SQLite BUSY: %s", a.cause())
		}
	})
	t.Run("filesystem_busy_kind", func(t *testing.T) {
		cliartifact.ParallelProcess(t)
		f := newEnrollmentFixtureExplicit(t)
		path := filepath.Join(f.root, ".weft", "daemon.db")
		if err := admissionstore.New(path).Initialize(t.Context()); err != nil {
			t.Fatal(err)
		}
		f.setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
		a := startEnrollmentBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALFilesystem, Role: enrollmenttest.WALCreator})
		a.expect(t, 'T')
		a.resume(t)
		a.expect(t, 'S')
		a.collectWhilePaused(t)
		t.Log("filesystem: owner acknowledged GC at S; take genuine external writer")
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := db.Close(); err != nil {
				t.Errorf("close source writer: %v", err)
			}
		}()
		if _, err = db.Exec("BEGIN IMMEDIATE"); err != nil {
			t.Fatal(err)
		}
		a.resume(t)
		ae := a.cmd.Wait()
		if _, err = db.Exec("ROLLBACK"); err != nil {
			t.Fatal(err)
		}

		cause := a.cause()
		// The BUSY leaf must carry its own construction site; the frames
		// elsewhere in the trace do not prove that the leaf captured them.
		site := busyLeafSite(t, cause)
		if !bytes.Contains(cause, []byte("sqlite: 5")) || !strings.Contains(site, "adhoclease.withEnrollmentFilesystem") || !strings.Contains(site, "adhoclease.enrollIssuerPrepared") {
			t.Fatalf("filesystem barrier missed captured BUSY site: site=%q cause=%s", site, cause)
		}
		enrollmentKind(t, a.out.Bytes(), a.diag.Bytes(), ae, "adhoc_enrollment_filesystem_busy")
		out, diag, err := f.invoke(t)
		enrollmentKind(t, out, diag, err, "adhoc_enrollment_recovery_required")

	})

	t.Run("live_preparation", func(t *testing.T) {
		cliartifact.ParallelProcess(t)
		f := newEnrollmentFixtureExplicit(t)
		if e := admissionstore.New(filepath.Join(f.root, ".weft", "daemon.db")).Initialize(t.Context()); e != nil {
			t.Fatal(e)
		}
		f.setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
		a := startEnrollmentBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALPreparation, Role: enrollmenttest.WALCreator})
		a.expect(t, 'T')
		b := startEnrollmentBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALPreparation, Role: enrollmenttest.WALLoser})
		b.expect(t, 'L')
		a.resume(t)
		ae, be := a.cmd.Wait(), b.cmd.Wait()
		enrollmentConcurrentResults(t, a, b, ae, be)
	})
	t.Run("contended_healthy", func(t *testing.T) {
		cliartifact.ParallelProcess(t)
		f := newEnrollmentFixtureExplicit(t)
		cfg := f.seed(t)
		expected := f.enroll(t)
		db, e := sql.Open("sqlite", cfg.Path)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = db.Exec("PRAGMA journal_mode=DELETE"); e != nil {
			t.Fatal(e)
		}
		_ = db.Close()
		before := enrollmentLogicalSnapshot(t, cfg.Path)
		db, e = sql.Open("sqlite", cfg.Path)
		if e != nil {
			t.Fatal(e)
		}
		defer func() {
			if err := db.Close(); err != nil {
				t.Errorf("close enrollment journal: %v", err)
			}
		}()
		if _, e = db.Exec("BEGIN EXCLUSIVE"); e != nil {
			t.Fatal(e)
		}
		f.setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
		c := startEnrollmentBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALHealthy, Role: enrollmenttest.WALLoser})
		c.expect(t, 'B')
		stage := c.event(t)
		if stage == 'I' {
			c.expect(t, 'H')
		}
		if stage != 0 && stage != 'I' {
			t.Fatalf("healthy fallback stage %q", stage)
		}
		if _, e = db.Exec("ROLLBACK"); e != nil {
			t.Fatal(e)
		}
		_ = db.Close()
		if stage == 'I' {
			c.resume(t)
		}
		err := c.cmd.Wait()
		got := enrollmentResultFromOutput(t, f.root, c.out.Bytes(), c.diag.Bytes(), err)
		if expected != got || !reflect.DeepEqual(before, enrollmentLogicalSnapshot(t, cfg.Path)) {
			t.Fatal("contended healthy enrollment changed committed logical state")
		}
	})
	contendedRecovery := func(t *testing.T, direct bool) {
		t.Helper()
		f := newEnrollmentFixtureExplicit(t)
		cfg := f.seed(t)
		writer := enrollmentChildExplicit(t, f.inputs, "enroll-wal-writer", f.root)
		pipe, e := writer.StdoutPipe()
		if e != nil {
			t.Fatal(e)
		}
		input, e := writer.StdinPipe()
		if e != nil {
			t.Fatal(e)
		}
		var diag bytes.Buffer
		writer.Stderr = &diag
		if e = writer.Start(); e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { _ = writer.Process.Kill(); _ = writer.Wait(); _ = input.Close() })
		var snapshot struct {
			Keys map[string]struct {
				IssuerID    string `json:"issuer_id"`
				IssuerEpoch string `json:"issuer_epoch"`
			} `json:"keys"`
		}
		if e = json.NewDecoder(pipe).Decode(&snapshot); e != nil {
			t.Fatalf("committed WAL readiness: %v %s", e, &diag)
		}
		var expected enrollmentResult
		for _, key := range snapshot.Keys {
			expected.IssuerID, expected.IssuerEpoch = key.IssuerID, key.IssuerEpoch
		}
		if expected.IssuerID == "" || expected.IssuerEpoch == "" {
			t.Fatal("missing committed WAL issuer")
		}
		if e = writer.Process.Kill(); e != nil {
			t.Fatal(e)
		}
		_ = writer.Wait()
		_ = input.Close()
		if info, e := os.Stat(cfg.Path + "-wal"); e != nil || info.Size() == 0 {
			t.Fatalf("no committed WAL: %v", e)
		}
		before := enrollmentLogicalSnapshot(t, cfg.Path)
		f.setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
		reader := startEnrollmentBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALHealthyRecovery, Role: enrollmenttest.WALRecoveryPeer})
		reader.expect(t, 'R')
		if direct {
			// The translated driver's R is confined to the recovery peer.
			// The loser must report 261 from the real zero-wait schema query.
			probe := enrollmenttest.StartBarrier(t, f.shared(),
				enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALHealthyRecovery, Role: enrollmenttest.WALLoser},
				"enrollment-wal-proof", "schema_recovery", cfg.Path)
			expectWALProof(t, probe, 'R')
			reader.resume(t)
			if err := reader.cmd.Wait(); err != nil {
				t.Fatalf("recovery reader: %v %s", err, reader.diag.Bytes())
			}
			return
		}
		c := startEnrollmentBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALHealthyRecovery, Role: enrollmenttest.WALLoser})
		c.expect(t, 'R')
		stage := c.event(t)
		reader.resume(t)
		if e := reader.cmd.Wait(); e != nil {
			t.Fatalf("recovery reader: %v %s", e, &reader.diag)
		}
		if stage == 'I' {
			c.resume(t)
		} else if stage != 0 {
			t.Fatalf("recovery convergence stage %q", stage)
		}
		err := c.cmd.Wait()
		got := enrollmentResultFromOutput(t, f.root, c.out.Bytes(), c.diag.Bytes(), err)
		if got.IssuerID != expected.IssuerID || got.IssuerEpoch != expected.IssuerEpoch || !reflect.DeepEqual(before, enrollmentLogicalSnapshot(t, cfg.Path)) {
			t.Fatal("recovery enrollment changed committed logical state")
		}
	}
	t.Run("contended_healthy_recovery", func(t *testing.T) {
		cliartifact.ParallelProcess(t)
		contendedRecovery(t, false)
	})
	t.Run("base_busy_recovery", func(t *testing.T) {
		cliartifact.ParallelProcess(t)
		contendedRecovery(t, true)
	})
	for _, role := range []string{"direct-open", "direct-effect"} {
		t.Run("healthy_actual_use_recovery/"+role, func(t *testing.T) {
			cliartifact.ParallelProcess(t)
			f := newEnrollmentFixtureExplicit(t)
			cfg := f.seed(t)
			writer := enrollmentChildExplicit(t, f.inputs, "enroll-wal-writer", f.root)
			pipe, err := writer.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			input, err := writer.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			var diag bytes.Buffer
			writer.Stderr = &diag
			if err := writer.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = writer.Process.Kill()
				_ = writer.Wait()
				if err := input.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
					t.Error(err)
				}
			})
			var snapshot json.RawMessage
			if err := json.NewDecoder(pipe).Decode(&snapshot); err != nil {
				t.Fatalf("committed WAL readiness: %v %s", err, diag.Bytes())
			}
			if err := writer.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			if err := writer.Wait(); err == nil {
				t.Fatal("WAL writer unexpectedly succeeded")
			}
			f.setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
			f.setenv("GO_WEFT_ACTUAL_PATH", cfg.Path)
			f.setenv("GO_WEFT_ACTUAL_RUNTIME", cfg.Layout.Root)
			f.setenv("GO_WEFT_ACTUAL_ISSUER", cfg.IssuerDirectory)
			reader := startEnrollmentBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALActualUse, Role: enrollmenttest.WALRecoveryPeer})
			reader.expect(t, 'R')
			opener := startEnrollmentBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALActualUse, Role: enrollmenttest.WALRole(role)})
			stage := opener.event(t)
			if stage != 'H' {
				err := opener.cmd.Wait()
				reader.resume(t)
				if err := reader.cmd.Wait(); err != nil {
					t.Error(err)
				}
				t.Fatalf("healthy actual-use opener must wait through real WAL recovery: stage=%q exit=%v stdout=%s stderr=%s", stage, err, opener.out.Bytes(), opener.diag.Bytes())
			}
			reader.resume(t)
			reader.expect(t, 0)
			if err := reader.cmd.Wait(); err != nil {
				t.Fatalf("recovery reader: %v %s", err, reader.diag.Bytes())
			}
			opener.resume(t)
			opener.expect(t, 0)
			if err := opener.cmd.Wait(); err != nil {
				t.Fatalf("healthy actual-use open failed: %v %s", err, opener.diag.Bytes())
			}
		})
	}
	t.Run("external_recovery_cause_chain", func(t *testing.T) {
		cliartifact.ParallelProcess(t)
		f := newEnrollmentFixtureExplicit(t)
		path := filepath.Join(f.root, ".weft", "daemon.db")
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		f.setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
		publisher := startEnrollmentBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALRecoveryChain, Role: enrollmenttest.WALPublisher})
		publisher.expect(t, 'V')
		if err := publisher.cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		if err := publisher.cmd.Wait(); err == nil {
			t.Fatal("WAL publisher unexpectedly exited successfully")
		}
		if info, err := os.Stat(path + "-wal"); err != nil || info.Size() == 0 {
			t.Fatalf("missing committed WAL: %v", err)
		}
		reader := startEnrollmentBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALRecoveryChain, Role: enrollmenttest.WALRecoveryPeer})
		reader.expect(t, 'R')
		creator := startEnrollmentBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALRecoveryChain, Role: enrollmenttest.WALCreator})
		creator.expect(t, 0)
		ce := creator.cmd.Wait()
		enrollmentKind(t, creator.out.Bytes(), creator.diag.Bytes(), ce, "adhoc_enrollment_unavailable")
		reader.resume(t)
		reader.expect(t, 0)
		if err := reader.cmd.Wait(); err != nil {
			t.Fatalf("external recovery reader: %v %s", err, reader.diag.Bytes())
		}
		// The existing-only locator deliberately has no bootstrap authority.
		// An empty recovered journal must retain its real ErrNotFound cause.
		loser := startEnrollmentBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALRecoveryChain, Role: enrollmenttest.WALIdentityReader})
		loser.expect(t, 0)
		if err := loser.cmd.Wait(); err == nil {
			t.Fatal("existing-only locator adopted an empty journal")
		}
		if !bytes.Contains(creator.cause(), []byte("sqlite: 261")) || !bytes.Contains(loser.cause(), []byte("admission identity not found")) {
			t.Fatalf("external recovery did not capture creator 261 and the existing-only loser's ErrNotFound cause: creator=%s loser=%s", creator.cause(), loser.cause())
		}
		t.Logf("real recovery causes: creator=%s loser=%s", creator.cause(), loser.cause())
	})
	t.Run("forced_busy_kind", func(t *testing.T) {
		cliartifact.ParallelProcess(t)
		f := newEnrollmentFixtureExplicit(t)
		cfg := f.seed(t)
		db, e := sql.Open("sqlite", cfg.Path)
		if e != nil {
			t.Fatal(e)
		}
		defer func() {
			if err := db.Close(); err != nil {
				t.Errorf("close enrollment journal: %v", err)
			}
		}()
		if _, e = db.Exec("PRAGMA journal_mode=DELETE"); e != nil {
			t.Fatal(e)
		}
		if _, e = db.Exec("BEGIN EXCLUSIVE"); e != nil {
			t.Fatal(e)
		}
		out, diag, err := f.invoke(t, "--rotate")
		enrollmentKind(t, out, diag, err, "adhoc_enrollment_unavailable")
		if _, e = db.Exec("ROLLBACK"); e != nil {
			t.Fatal(e)
		}
	})
}

// busyLeafSite is the captured construction site of the SQLITE_BUSY leaf in
// a typed failure cause, or "" when no such leaf recorded one.
func busyLeafSite(t *testing.T, raw []byte) string {
	t.Helper()
	_, rest, ok := bytes.Cut(raw, []byte("typed-cause: "))
	if !ok {
		return ""
	}
	line, _, _ := bytes.Cut(rest, []byte{'\n'})
	type node struct {
		Type, Site string
		Code       int
		Children   []node
	}
	var root node
	if err := json.Unmarshal(line, &root); err != nil {
		t.Fatalf("invalid typed cause: %v %s", err, raw)
	}
	var find func(node) string
	find = func(n node) string {
		if n.Type == "*sqlite.Error" && n.Code == 5 && n.Site != "" {
			return n.Site
		}
		for _, child := range n.Children {
			if site := find(child); site != "" {
				return site
			}
		}
		return ""
	}
	return find(root)
}
