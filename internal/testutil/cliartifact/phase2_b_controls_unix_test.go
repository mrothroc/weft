//go:build unix

package cliartifact

import (
	"context"
	"debug/buildinfo"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func init() {
	deltaUnitCases = []deltaProcessCase{{"canonical_overlay_aliases", testDeltaCanonicalAliases}, {"cancellation_census_logic", testDeltaCancellationCensusLogic}, {"owned_command_cancel_config", testOwnedCommandCancelConfiguration}}
	deltaProcessCases = []deltaProcessCase{
		{"r27_absent_hint", testR27ActualAbsentHint},
		{"actual_overlay", func(t *testing.T) { testDeltaProcess(t, EnrollmentOverlay) }},
		{"actual_ordinary_conflict", func(t *testing.T) { testDeltaActualConflict(t, EnrollmentOverlay) }},
		{"actual_parent_modfile_conflict", func(t *testing.T) { testDeltaActualConflict(t, EnrollmentWAL) }},
		{"actual_wal", func(t *testing.T) { testDeltaProcess(t, EnrollmentWAL) }},
		{"racy_variant", testDeltaRacyVariant},
		{"cover_without_parent_files", testDeltaCoverlessParent},
		{"actual_cancellation", testDeltaProcessCancellation},
	}
}
func deltaProcessCommand(t *testing.T, kind DriverDelta) *driverProcessFixture {
	t.Helper()
	c, err := loadBuildContext()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	source := []byte("package cli\nimport(\"fmt\";\"os\";\"testing\")\nfunc TestPhase2BDeltaFixture(t *testing.T){fmt.Println(\"P2_DELTA_REACHED\");os.Exit(77)}\n")
	overlay := deltaControlOverlay(t, c, "internal/cli/p2_delta_fixture_test.go", string(source))
	output := filepath.Join(dir, "fixture.test")
	args := []string{"test", "-c", "-p", "1"}
	if kind == EnrollmentWAL {
		for _, name := range []string{"go.mod", "go.sum"} {
			raw, err := readSelectedInput(filepath.Join(c.Root, name))
			if err != nil {
				t.Fatal(err)
			}
			if name == "go.mod" {
				raw, err = WALModuleManifest(c.Root, raw)
				if err != nil {
					t.Fatal(err)
				}
			}
			if err = root.WriteFile(name, raw, 0600); err != nil {
				t.Fatal(err)
			}
		}
		args = append(args, "-modfile", filepath.Join(dir, "go.mod"))
	}
	args = append(args, "-overlay", overlay, "-o", output, "./internal/cli")
	return &driverProcessFixture{context: c, args: args, output: output}
}

type driverProcessFixture struct {
	context BuildContext
	args    []string
	output  string
}

func testDeltaProcess(t *testing.T, kind DriverDelta) {
	checkShimGroupKill(t)
	f := deltaProcessCommand(t, kind)
	cmd := ownedGoCommand(t.Context(), f.args...)
	cmd.Dir = f.context.Root
	cmd.Env = CompilerEnvironment()
	if kind == EnrollmentWAL {
		cmd.Env = replaceEnv(cmd.Env, "GOWORK", "off")
	}
	if out, err := RunCLICompileContext(t.Context(), cmd, kind); err != nil {
		t.Fatalf("actual delta compile: %v %s", err, out)
	}
	if err := verifyCLIOverride(f.context, f.output); err != nil {
		t.Fatal(err)
	}
	out, err := runR15Group(t, f.output, []string{"-test.run=^TestPhase2BDeltaFixture$"}, cmd.Env, shimExecHangGuard)
	if errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("BLOCKED: delta fixture did not finish within %s exec-admission hang guard: %s", shimExecHangGuard, out)
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 77 || !strings.Contains(out, "P2_DELTA_REACHED") {
		t.Fatalf("delta fault did not execute: %v %s", err, out)
	}
	raw, err := readSelectedInput(f.output + ".verified.json")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("direct compiled delta %s receipt/independent attestation: %s", kind, raw)
}
func testDeltaCoverlessParent(t *testing.T) {
	c, err := loadBuildContext()
	if err != nil {
		t.Fatal(err)
	}
	if !c.Mode.Cover || c.Mode.CoverPkg != "./internal/cli" {
		t.Fatal("coordinator: run with -coverpkg=./internal/cli so this parent is not selected for coverage")
	}
	testDeltaProcess(t, EnrollmentOverlay)
}
func testDeltaRacyVariant(t *testing.T) {
	checkShimGroupKill(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "race.go")
	deltaControlWrite(t, file, []byte("package main\nimport \"sync\"\nfunc main(){var n int;var w sync.WaitGroup;for range 2{w.Add(1);go func(){defer w.Done();for range 100000{n++}}()};w.Wait()}\n"))
	normal := deltaSetupArtifact(t, file, []string{"build"})
	info, err := buildinfo.ReadFile(normal)
	if err != nil {
		t.Fatal(err)
	}
	observed := false
	for _, s := range info.Settings {
		if s.Key == "-race" {
			observed = s.Value == "true"
		}
	}
	c := BuildContext{Schema: 1, Mode: BuildMode{Race: true}}
	deltaControlRefusal(t, verifyDriverMode(c, DriverAttestation{Digest: contextDigest(c), Race: observed}), "race mode mismatch")
	race := deltaSetupArtifact(t, file, []string{"build", "-race"})
	out, err := runR15Group(t, race, nil, replaceEnv(CompilerEnvironment(), "GORACE", "atexit_sleep_ms=0 halt_on_error=1"), shimExecHangGuard)
	if errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("BLOCKED: race fixture did not finish within %s exec-admission hang guard: %s", shimExecHangGuard, out)
	}
	if err == nil || !strings.Contains(out, "DATA RACE") {
		t.Fatalf("independent racy fixture was not caught: %v %s", err, out)
	}
}
func testDeltaProcessCancellation(t *testing.T) {
	checkShimGroupKill(t)
	// Prewarm shared dependencies before measuring the nonce-bearing workload;
	// cold dependency compilation must not inflate the cancellation allowance.
	if !t.Run("warm_dependencies", func(t *testing.T) {
		f := deltaProcessCommand(t, EnrollmentWAL)
		cmd := ownedGoCommand(t.Context(), f.args...)
		cmd.Dir = f.context.Root
		cmd.Env = CompilerEnvironment()
		if out, err := RunCLICompileContext(t.Context(), cmd, EnrollmentWAL); err != nil {
			t.Fatalf("dependency warmup: %v %s", err, out)
		}
	}) {
		return
	}
	var calibration time.Duration
	var calibrationNonce string
	if !t.Run("calibration", func(t *testing.T) {
		f, nonce := deltaCancellationFixture(t)
		calibrationNonce = nonce
		cmd := ownedGoCommand(t.Context(), f.args...)
		cmd.Dir = f.context.Root
		cmd.Env = CompilerEnvironment()
		start := time.Now()
		if out, err := RunCLICompileContext(t.Context(), cmd, EnrollmentWAL); err != nil {
			t.Fatalf("uncancelled calibration: %v %s", err, out)
		}
		calibration = time.Since(start)
		if err := verifyCLIOverride(f.context, f.output); err != nil {
			t.Fatal(err)
		}
		t.Logf("uncancelled public cache-missing compile: %s", calibration)
	}) {
		return
	}
	t.Run("cancel_during_compile", func(t *testing.T) {
		f, nonce := deltaCancellationFixture(t)
		if nonce == calibrationNonce {
			t.Fatal("calibration and cancellation must miss independent cache keys")
		}
		before := deltaCancellationPublications(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		cmd := ownedGoCommand(ctx, f.args...)
		cmd.Dir = f.context.Root
		cmd.Env = CompilerEnvironment()
		bound := calibration / 4
		entryCtx, entryStop := context.WithTimeout(t.Context(), 4*calibration)
		defer entryStop()
		watch, err := newDeltaCancellationCensus(entryCtx)
		if err != nil {
			t.Fatalf("compile never entered: census root capture failed: %v", err)
		}
		expectedGo, err := filepath.EvalSymlinks(f.context.Go)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		done := make(chan error, 1)
		go func() { _, err := RunCLICompileContext(ctx, cmd, EnrollmentWAL); done <- err }()
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		entered := false
		for !entered {
			select {
			case err := <-done:
				t.Fatalf("compile never entered: public call returned %v", err)
			case <-entryCtx.Done():
				t.Fatalf("compile never entered: %v", entryCtx.Err())
			case <-ticker.C:
				entered, err = watch.entered(entryCtx, expectedGo, nonce)
				if err != nil {
					t.Fatalf("compile never entered: census/argv evidence failed: %v", err)
				}
			}
		}
		t.Logf("owned compiler entered: pid=%d birth=%s", watch.compiler.PID, watch.compiler.Birth)
		cancel()
		watch.logTree(t, entryCtx, "after_cancel")
		// Let an ignore-ctx mutant finish the same finite compile, then fail
		// the measured ratio. This separate safety fuse is not the pass bound.
		deadline := time.NewTimer(4 * calibration)
		defer deadline.Stop()
		for {
			select {
			case err := <-done:
				elapsed := time.Since(start)
				watch.logTree(t, entryCtx, "at_return")
				t.Logf("public compile returned: elapsed=%s calibration=%s ratio=%f", elapsed, calibration, float64(elapsed)/float64(calibration))
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("actual compile ignored caller cancellation: %v", err)
				}
				if elapsed >= bound {
					t.Fatalf("cancellation exceeded calibrated bound: elapsed=%s bound=%s calibration=%s", elapsed, bound, calibration)
				}
				drainCtx, drainStop := context.WithTimeout(t.Context(), calibration/4)
				defer drainStop()
				for {
					gone, err := watch.gone(drainCtx)
					if err != nil {
						t.Fatalf("compiler drain unverifiable: %v", err)
					}
					if gone {
						break
					}
					select {
					case <-drainCtx.Done():
						t.Fatalf("compiler or descendants remain after cancellation: %v", watch.known)
					case <-ticker.C:
					}
				}
				t.Logf("compiler and retained descendants absent: %v", watch.known)
				assertDeltaCancellationUnpublished(t, f.output, before)
				t.Logf("cancelled public compile: %s; calibration=%s; ratio=%f; compiler tree gone; no artifact or receipt published", elapsed, calibration, float64(elapsed)/float64(calibration))
				return
			case <-ticker.C:
				if _, err := watch.gone(entryCtx); err != nil {
					t.Fatalf("compiler census failed: %v", err)
				}
			case <-deadline.C:
				t.Fatalf("cancellation exceeded calibrated bound: safety deadline reached before return; bound=%s calibration=%s", bound, calibration)
			}
		}
	})
}

func testDeltaCanonicalAliases(t *testing.T) {
	c := deltaControlContext(t)
	alias := filepath.Join(c.Root, "alias.go")
	if err := os.Symlink("a.go", alias); err != nil {
		t.Fatal(err)
	}
	c.CompilerFlags = []string{"-overlay=" + deltaControlOverlay(t, c, "alias.go", "parent")}
	flags := []string{"-p=1", "-overlay=" + deltaControlOverlay(t, c, "b.go", "fixture")}
	p, err := prepareDriverInputs(c, EnrollmentOverlay, flags, []string{"GOWORK=off"})
	if err != nil {
		t.Fatal(err)
	}
	if string(p.Overlay[alias]) != "parent" || p.Inputs.Overlay[filepath.Join(c.Root, "a.go")] != bytesDigest([]byte("parent")) {
		t.Fatal("Go source spelling or canonical identity lost")
	}
	flags = []string{"-p=1", "-overlay=" + deltaControlOverlay(t, c, "a.go", "same identity")}
	_, err = prepareDriverInputs(c, EnrollmentOverlay, flags, []string{"GOWORK=off"})
	deltaControlRefusal(t, err, "ordinary source overlay collision")
}

func testDeltaActualConflict(t *testing.T, kind DriverDelta) {
	checkShimGroupKill(t)
	c, err := loadBuildContext()
	if err != nil {
		t.Fatal(err)
	}
	f := deltaProcessCommand(t, kind)
	if kind == EnrollmentOverlay {
		path := "internal/daemon/adhoclease/continuity_unix.go"
		raw, err := readSelectedInput(filepath.Join(c.Root, path))
		if err != nil {
			t.Fatal(err)
		}
		overlay := deltaControlOverlay(t, c, path, string(append(raw, []byte("\n// B conflict control\n")...)))
		for n, arg := range f.args {
			if arg == "-overlay" {
				f.args[n+1] = overlay
			}
		}
		parent := selectedDriverFlag(append(append([]string{}, c.CompilerEnvironmentFlags...), c.CompilerFlags...), "overlay")
		if parent == "" {
			t.Fatal("coordinator: ordinary conflict requires the parent continuity_unix.go overlay")
		}
	} else if selectedDriverFlag(append(append([]string{}, c.CompilerEnvironmentFlags...), c.CompilerFlags...), "modfile") == "" {
		t.Fatal("coordinator: WAL conflict requires parent -modfile")
	}
	artifacts.Lock()
	before := 0
	for _, n := range artifacts.builds {
		before += n
	}
	artifacts.Unlock()
	cmd := ownedGoCommand(t.Context(), f.args...)
	cmd.Dir = c.Root
	cmd.Env = CompilerEnvironment()
	_, err = RunCLICompileContext(t.Context(), cmd, kind)
	reason := "ordinary source overlay collision"
	if kind == EnrollmentWAL {
		reason = "parent modfile conflicts with EnrollmentWAL"
	}
	deltaControlRefusal(t, err, reason)
	artifacts.Lock()
	after := 0
	for _, n := range artifacts.builds {
		after += n
	}
	artifacts.Unlock()
	if before != after {
		t.Fatalf("conflict reached compiler: before=%d after=%d", before, after)
	}
	if _, err := os.Stat(f.output); !os.IsNotExist(err) {
		t.Fatalf("conflict published output: %v", err)
	}
}

func deltaSetupArtifact(t *testing.T, target string, flags []string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 180*time.Second)
	defer cancel()
	path, err := BuildArtifact(ctx, target, flags, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return path
}
