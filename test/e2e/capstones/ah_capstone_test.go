package capstones

import (
	"debug/buildinfo"
	"flag"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/testutil/e2ehost"
)

var ahCPUCalibrations = []e2ehost.CPUCalibration{
	{
		Host: e2ehost.CPUHostClass{OS: "darwin", Arch: "arm64", LogicalCPUs: 10,
			Hardware: "hw.model=MacBookPro18,2 machdep.cpu.brand_string=Apple M1 Max"},
		Compiler: "go1.27.3", Date: "2026-11-21", Revision: "46e53244c702175341a9199357a9ca113c10ff87",
		// Samples 2 and 3 started above load1 10 but stand: a loaded sample can only loosen the
		// limit by raising the maximum, and here the maximum is the low-load sample 1.
		Samples: [3]e2ehost.CPUCalibrationSample{
			{CPU: 88053 * time.Millisecond, Wall: 76300 * time.Millisecond, Load1: 9.7},
			{CPU: 85128 * time.Millisecond, Wall: 73500 * time.Millisecond, Load1: 16.6},
			{CPU: 86424 * time.Millisecond, Wall: 77600 * time.Millisecond, Load1: 15.7},
		},
	},
	{
		Host: e2ehost.CPUHostClass{OS: "linux", Arch: "amd64", LogicalCPUs: 8,
			Hardware: "vendor_id=AuthenticAMD cpu_family=23 model=49 stepping=0 model_name=AMD EPYC 7B12"},
		Compiler: "go1.27.3", Date: "2026-11-21", Revision: "46e53244c702175341a9199357a9ca113c10ff87",
		Samples: [3]e2ehost.CPUCalibrationSample{
			{CPU: 142912 * time.Millisecond, Wall: 81500 * time.Millisecond, Load1: 3.45},
			// Low-load retake with an in-run guard (load1 1.79 at start, at most 2.2 during the run).
			// It replaces 151.247 s (load1 16.8 at start) and a discarded 165.571 s retake whose
			// start was under 10 but whose run was contended by concurrent work on the host.
			{CPU: 140951 * time.Millisecond, Wall: 79473 * time.Millisecond, Load1: 1.79},
			{CPU: 145653 * time.Millisecond, Wall: 81800 * time.Millisecond, Load1: 7.2},
		},
	},
}

// TestAHCapstone uses one make-built host for nine task verdicts. See
// docs/architecture/e2e-capstones.md for reviewer-only baseline/mutation commands.
// WEFT_CAPSTONE_BINARY requires WEFT_AH_SOURCE_FIXTURE for guarded source tests;
// missing ownership fails those arms explicitly and never mutates an external tree.
func TestAHCapstone(t *testing.T) {
	started := time.Now()
	t.Cleanup(func() {
		t.Logf("AH total wall-clock including fixture cleanup: %.3fs", time.Since(started).Seconds())
	})
	mode := os.Getenv("WEFT_AH_CPU_CALIBRATE")
	if mode != "" && mode != "1" {
		t.Fatal("WEFT_AH_CPU_CALIBRATE must be unset or 1")
	}
	if os.Getenv("WEFT_CAPSTONE_BINARY") != "" {
		if mode != "" {
			t.Fatal("AH calibration requires the default acquired binary")
		}
		t.Log("AH affordability exempt for the supplied reviewer binary")
		ahRunVerdicts(t, "")
		return
	}

	host, probeErr := e2ehost.RuntimeCPUHostClass()
	compiler := runtime.Version()
	if mode == "1" {
		if probeErr != nil {
			t.Fatalf("AH calibration requires an identifiable host: %s: %v", host, probeErr)
		}
		if strings.Contains(flag.Lookup("test.run").Value.String(), "/") || flag.Lookup("test.skip").Value.String() != "" {
			t.Fatal("AH calibration requires the full TestAHCapstone selection")
		}
		ahRunMeasured(t, host, compiler, e2ehost.CPUCalibration{}, 0)
		return
	}

	err := e2ehost.RunCalibratedCPU(ahCPUCalibrations, host, compiler, probeErr, func(message string) { t.Log(message) },
		func(record e2ehost.CPUCalibration, limit time.Duration) {
			if limit == 0 {
				ahRunVerdicts(t, "")
				return
			}
			ahRunMeasured(t, host, compiler, record, limit)
		},
	)
	if err != nil {
		t.Fatalf("AH affordability gate: %v", err)
	}
}

func ahRunMeasured(t *testing.T, host e2ehost.CPUHostClass, compiler string, calibration e2ehost.CPUCalibration, limit time.Duration) {
	t.Helper()
	started := time.Now()
	cpu, err := e2ehost.StartCPUCost()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cost, err := cpu.Elapsed()
		if err != nil {
			t.Errorf("AH CPU accounting: %v", err)
			return
		}
		if limit == 0 {
			if !t.Failed() && cost > 0 {
				t.Errorf("AH CPU CALIBRATION SAMPLE (intentional nonzero): %s compiler=%s cpu_ns=%d wall=%s GOMAXPROCS=%d",
					host, compiler, cost.Nanoseconds(), time.Since(started), runtime.GOMAXPROCS(0))
			} else {
				t.Error("AH CPU calibration sample invalid: incomplete or failed verdicts, cleanup or measurement")
			}
			return
		}
		t.Logf("AH total CPU including acquisition and fixture cleanup: %.3fs (limit %.3fs) %s compiler=%s calibration_date=%s calibration_revision=%s",
			cost.Seconds(), limit.Seconds(), host, compiler, calibration.Date, calibration.Revision)
		if err := e2ehost.CheckCalibratedCPU(cost, limit); err != nil {
			t.Errorf("AH affordability gate: %v", err)
		}
	})
	ahRunVerdicts(t, compiler)
}

func ahRunVerdicts(t *testing.T, compiler string) {
	t.Helper()
	started := time.Now()
	h := ahAcquireBinary(t)
	if compiler != "" {
		info, err := buildinfo.ReadFile(h.binary)
		if err != nil {
			t.Fatalf("AH CPU calibration cannot verify the acquired compiler: %v", err)
		}
		if info.GoVersion != compiler {
			t.Fatalf("AH CPU calibration compiler mismatch: acquired=%s running=%s", info.GoVersion, compiler)
		}
	}
	tests := []struct {
		name string
		run  func(*testing.T, ahHost)
	}{
		{"01_1000000000000014_docregions_continues", ahDocregions},
		{"02_1000000000000015_installed_assets", ahAssets},
		{"03_1000000000000016_host_freshness", ahFreshness},
		{"04_1000000000000017_doc_rank_and_provenance", ahDocRank},
		{"05_1000000000000018_freshness_envelope", ahEnvelope},
		{"06_1000000000000019_plugin_check", ahPluginCheck},
		{"07_1000000000000020_live_topic_set", ahLiveTopics},
		{"08_1000000000000021_inventory_snapshot_age", ahInventory},
		{"09_1000000000000022_linked_worktree_provenance", ahLinked},
	}
	ranTasks := 0
	for _, tc := range tests {
		ran := false
		pass := t.Run(tc.name, func(t *testing.T) { ran = true; tc.run(t, h) })
		if ran {
			ranTasks++
			t.Logf("AH verdict %s pass=%t", tc.name, pass)
		} else {
			t.Logf("AH verdict %s NOT_RUN (test filter)", tc.name)
		}
	}
	if ranTasks == len(tests) {
		ahCollisionMatrix(t, h)
	}
	t.Logf("AH added wall-clock including acquisition and cleanup of scenarios: %.3fs", time.Since(started).Seconds())
}
