//go:build unix

package cliartifact

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func init() {
	bOwnerProcessCases = []deltaProcessCase{
		{"stock_no_pkg_config", testBStockTools},
		{"r25_ordering", testBR25Ordering},
		{"r25_reaped_refusal", testBR25ReapedRefusal},
		{"telemetry_recorder", testBTelemetryRecorder},
		{"guardian_ceiling", testBGuardianCeiling},
		{"merged_helpers", testBMergedOwnerHelpers},
		{"entry_ceiling", func(t *testing.T) { bRunMergedRoot(t, "r15_entry_ticket") }},
		{"scrubbed_binding", func(t *testing.T) { bRunMergedRoot(t, "r8_shim") }},
	}
}

func bNewAdmission(t *testing.T, pkg string) bAdmission {
	t.Helper()
	overlay, pool := guardedFixtureOverlay(t)
	nonce := filepath.Base(pool)
	guard := overlay["tools/cli-test-build-context/p2_fixture_entry_guard.go"]
	if pkg != "main" {
		guard = []byte(strings.Replace(string(guard), "package main", "package "+pkg, 1))
	}
	a := bAdmission{Watchdog: os.Getenv("GO_WEFT_P2_WATCHDOG_ACK"), Guard: guard, ExpectedGuard: guard, Pool: pool, Nonce: nonce, Limit: 180 * time.Second, Recursive: true, Package: pkg}
	if err := a.check(true); err != nil {
		t.Fatal(err)
	}
	return a
}

// One artifact implementation; no resolver/compiler/cache is added here. The
// recipe key binds the exact immutable guard bytes and the fixture source.
func bCompile(t *testing.T, a bAdmission, target string, flags []string, overlay map[string][]byte) bAdmission {
	t.Helper()
	if err := a.check(true); err != nil {
		t.Fatal(err)
	}
	if err := bAdmitOverlay(a, target, flags, overlay); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 180*time.Second)
	defer cancel()
	binary, err := BuildArtifactEnvironment(ctx, target, flags, overlay, nil, CompilerEnvironment())
	if err != nil {
		t.Fatal(err)
	}
	a.Binary = binary
	raw, err := bReadFixture(binary)
	if err != nil {
		t.Fatal(err)
	}
	a.ExpectedBinary = bytesDigest(raw)
	t.Logf("admitted recipe=%s binary=%s guard=%s nonce=%s", ArtifactKey(target, flags, overlay, nil), a.ExpectedBinary, bytesDigest(a.Guard), a.Nonce)
	return a
}
func bRun(t *testing.T, a bAdmission, args, env []string, setup bool) (string, error) {
	t.Helper()
	if a.Binary == "" {
		t.Fatal("missing admitted executable")
	}
	if err := a.check(setup); err != nil {
		t.Fatal(err)
	}
	return runR15Group(t, a.Binary, args, env, a.Limit)
}
func testBStockTools(t *testing.T) {
	bRunMergedRoot(t, "r7_tools")
}
func testBMergedOwnerHelpers(t *testing.T) {
	for _, scenario := range bOwnerScenarios {
		t.Run(scenario, func(t *testing.T) {
			if bR25OwnerCase(scenario) {
				if err := bR25EngineBounds(180 * time.Second); err != nil {
					t.Fatal(err)
				}
			}
			poison := bNewAdmission(t, "main")
			poison = bCompile(t, poison, "./tools/cli-test-build-context", []string{"build", "-p", "1"}, map[string][]byte{
				"tools/cli-test-build-context/p2_fixture_entry_guard.go": poison.Guard,
				"tools/cli-test-build-context/main.go":                   bGuardianSource(poison.Pool, ""),
			})
			// A byte-identical copy keeps the same compile-time pool and nonce.
			raw, err := bReadFixture(poison.Binary)
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			if err := root.WriteFile("go", raw, 0700); err != nil {
				t.Fatal(err)
			}
			poison.Binary = filepath.Join(dir, "go")
			if err := poison.check(true); err != nil {
				t.Fatal(err)
			}
			if bR25OwnerCase(scenario) {
				c, err := loadBuildContext()
				if err != nil {
					t.Fatal(err)
				}
				out, err := bR25OwnerRun(t, scenario, poison, c)
				t.Log(out.Output)
				if err = bR25AcceptOutcome(scenario, out, err); err != nil {
					t.Fatalf("owner actual helper: %v", err)
				}
				return
			}
			probe := bNewAdmission(t, "processtest")
			probe = bCompile(t, probe, "./internal/cli/processtest", []string{"test", "-c", "-p", "1"}, map[string][]byte{
				"internal/cli/processtest/p2_b_guard_test.go": probe.Guard,
				"internal/cli/processtest/p2_b_owner_test.go": []byte(bMergedOwnerProbe),
			})
			c, err := loadBuildContext()
			if err != nil {
				t.Fatal(err)
			}
			probe = bBindProbe(t, probe, c)
			env := bProbeEnvironment(os.Environ(), scenario, dir, t.TempDir(), c.BuildEnvironment["GOROOT"])
			env = replaceEnv(env, "GO_WEFT_P2_POISON_HIT", filepath.Join(poison.Pool, "poison-hit"))
			out, err := bRun(t, probe, []string{"-test.run=^TestPhase2BActualOwnerHelpers$", "-test.v=true"}, env, true)
			if err != nil {
				t.Fatalf("merged actual helper: %v\n%s", err, out)
			}
			marker, entries, err := bR25ReadPoison(poison)
			if err != nil {
				t.Fatal(err)
			}
			if err = bR25CheckGreenPoison(marker, entries); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func testBGuardianCeiling(t *testing.T) {
	a := bNewAdmission(t, "main")
	a = bCompile(t, a, "./tools/cli-test-build-context", []string{"build", "-p", "1"}, map[string][]byte{
		"tools/cli-test-build-context/p2_fixture_entry_guard.go": a.Guard,
		"tools/cli-test-build-context/main.go":                   bGuardianSource(a.Pool, "@self"),
	})
	a.Limit = 1500 * time.Millisecond
	out, err := bRun(t, a, nil, os.Environ(), false)
	if err == nil || errors.Is(err, os.ErrDeadlineExceeded) || !strings.Contains(out, "phase2_B_poison_delegation_refused") {
		t.Fatalf("guardian did not refuse at independent ceiling: %v %s", err, out)
	}
	for n := range 4 {
		if _, err := os.Stat(filepath.Join(a.Pool, fmt.Sprintf("entry-%d", n))); err != nil {
			t.Fatal(err)
		}
	}
	for n := range 3 {
		if _, err := os.Stat(filepath.Join(a.Pool, fmt.Sprintf("delegation-%d", n))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(a.Pool, "entry-4")); !os.IsNotExist(err) {
		t.Fatal("guardian exceeded four entry tickets")
	}
	t.Log("WATCHED guardian ceiling: three serial delegations/four accepted entries; unconditional group kill and Wait complete")
}

// Bound the entire merged helper suite, including its setup, rather than merely
// recording a deadline in an admission object. Bodies remain the real source.
func bRunMergedRoot(t *testing.T, name string) {
	t.Helper()
	a := bNewAdmission(t, "cliartifact")
	a = bCompile(t, a, "./internal/testutil/cliartifact", []string{"test", "-c", "-p", "1"}, map[string][]byte{
		"internal/testutil/cliartifact/p2_b_guard_test.go": a.Guard,
	})
	env := replaceEnv(os.Environ(), "GO_WEFT_P2_OWNER_PROCESS", "0")
	out, err := bRun(t, a, []string{"-test.run=^TestCLIArtifactDriverBuildMode/" + name + "$", "-test.timeout=170s"}, env, true)
	if err != nil {
		t.Fatalf("merged helper %s: %v\n%s", name, err, out)
	}
	t.Logf("merged real-source %s under 180s group bound: %s", name, out)
}
