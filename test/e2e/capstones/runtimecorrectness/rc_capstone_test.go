//go:build darwin || linux

// Package runtimecorrectness holds TestRCCapstone, the assembled-host capstone
// for the Runtime correctness I release. Every arm drives the SAME selected weft
// binary in a hermetic temp root and asserts at a user-visible boundary: a CLI
// exit code, a typed dispatch terminal record, a CLI JSON envelope, or a row read
// through the CLI (tasks list_status_history / list_gate_evaluations). No arm
// reads a log substring.
//
// Arms are registered in rcArms; adding an arm is one registry entry plus one
// run function. The five remaining Runtime correctness I arms are intentionally
// NOT stubbed here — an unregistered arm does not run.
package runtimecorrectness

import (
	"flag"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/testutil/e2ehost"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// rcArm is one named release arm. proves names the user-visible task the arm
// pins, so a failure names the release item without a second lookup.
type rcArm struct {
	name   string
	proves string
	run    func(t *testing.T, binary string)
}

// rcArms is the arm registry. Register an arm by adding one entry and one
// function; an arm that cannot be written without a production change is left
// out and reported BLOCKED, never stubbed with a TODO.
func rcArms() []rcArm {
	return []rcArm{
		{
			name:   "design_resume_rejection_is_handled",
			proves: "7280: a design-stage review rejection after the reviewer published approval ends as terminal gate_refused (exit 1) with the findings recorded, never infrastructure_error / ARTIFACT_REVISION_CONFLICT",
			run:    rcArmDesignResumeRejection,
		},
		{
			name:   "worker_fail_pause_attributed_to_worker",
			proves: "4075: a worker's engine failure (task -> blocked) and a worker pause/escalation (task -> escalated) are attributed in status history to the worker identity, not \"system\"",
			run:    rcArmWorkerFailPauseAttribution,
		},
	}
}

// rcCPUCalibrations admits the calibrated Linux host class. The samples came
// from calibrate.sh run as an exclusive job on that class at the capstone's
// first revision; the raw transcript and derived limit are recorded on the
// release task. Any other host (including the macOS development hosts) stays
// unadmitted: e2ehost.RunCalibratedCPU reports "affordability skipped" there and
// still runs every verdict. See docs/architecture/e2e-capstones.md.
var rcCPUCalibrations = []e2ehost.CPUCalibration{
	{
		Host: e2ehost.CPUHostClass{OS: "linux", Arch: "amd64", LogicalCPUs: 8,
			Hardware: "vendor_id=AuthenticAMD cpu_family=23 model=49 stepping=0 model_name=AMD EPYC 7B12"},
		Compiler: "go1.27.3", Date: "2026-12-12", Revision: "f52f8ce7158c0e0e5295b6390e0a1026324891a6",
		// The job recorded load1 1.57 at its start and 1.41 at its end; load was not
		// captured per sample, so only the first sample carries the start reading.
		Samples: [3]e2ehost.CPUCalibrationSample{
			{CPU: 5882353 * time.Microsecond, Wall: 5945166 * time.Microsecond, Load1: 1.57},
			{CPU: 5828810 * time.Microsecond, Wall: 5864672 * time.Microsecond},
			{CPU: 5979500 * time.Microsecond, Wall: 5954240 * time.Microsecond},
		},
	},
}

// TestRCCapstone runs every registered arm against one selected binary. The CPU
// affordability hook follows the AH capstone: an empty calibration table marks
// this class pending calibration and runs the verdicts, while an admitted class
// enforces the derived limit. A supplied WEFT_CAPSTONE_BINARY is the reviewer's
// positive control and is exempt.
func TestRCCapstone(t *testing.T) {
	started := time.Now()
	t.Cleanup(func() {
		t.Logf("RC total wall-clock including fixture cleanup: %.3fs", time.Since(started).Seconds())
	})

	mode := os.Getenv("WEFT_RC_CPU_CALIBRATE")
	if mode != "" && mode != "1" {
		t.Fatal("WEFT_RC_CPU_CALIBRATE must be unset or 1")
	}
	if os.Getenv("WEFT_CAPSTONE_BINARY") != "" {
		if mode != "" {
			t.Fatal("RC calibration requires the default acquired binary")
		}
		t.Log("RC affordability exempt for the supplied reviewer binary")
		rcRunArms(t, "")
		return
	}

	host, probeErr := e2ehost.RuntimeCPUHostClass()
	compiler := runtime.Version()
	if mode == "1" {
		if probeErr != nil {
			t.Fatalf("RC calibration requires an identifiable host: %s: %v", host, probeErr)
		}
		if strings.Contains(flag.Lookup("test.run").Value.String(), "/") || flag.Lookup("test.skip").Value.String() != "" {
			t.Fatal("RC calibration requires the full TestRCCapstone selection")
		}
		rcRunMeasured(t, host, compiler, e2ehost.CPUCalibration{}, 0)
		return
	}

	err := e2ehost.RunCalibratedCPU(rcCPUCalibrations, host, compiler, probeErr, func(message string) { t.Log(message) },
		func(record e2ehost.CPUCalibration, limit time.Duration) {
			if limit == 0 {
				rcRunArms(t, "")
				return
			}
			rcRunMeasured(t, host, compiler, record, limit)
		},
	)
	if err != nil {
		t.Fatalf("RC affordability gate: %v", err)
	}
}

func rcRunMeasured(t *testing.T, host e2ehost.CPUHostClass, compiler string, calibration e2ehost.CPUCalibration, limit time.Duration) {
	t.Helper()
	started := time.Now()
	cpu, err := e2ehost.StartCPUCost()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cost, err := cpu.Elapsed()
		if err != nil {
			t.Errorf("RC CPU accounting: %v", err)
			return
		}
		if limit == 0 {
			if !t.Failed() && cost > 0 {
				t.Errorf("RC CPU CALIBRATION SAMPLE (intentional nonzero): %s compiler=%s cpu_ns=%d wall=%s GOMAXPROCS=%d",
					host, compiler, cost.Nanoseconds(), time.Since(started), runtime.GOMAXPROCS(0))
			} else {
				t.Error("RC CPU calibration sample invalid: incomplete or failed verdicts, cleanup or measurement")
			}
			return
		}
		t.Logf("RC total CPU including acquisition and fixture cleanup: %.3fs (limit %.3fs) %s compiler=%s calibration_date=%s calibration_revision=%s",
			cost.Seconds(), limit.Seconds(), host, compiler, calibration.Date, calibration.Revision)
		if err := e2ehost.CheckCalibratedCPU(cost, limit); err != nil {
			t.Errorf("RC affordability gate: %v", err)
		}
	})
	rcRunArms(t, compiler)
}

// rcRunArms resolves the one selected binary and runs every registered arm as
// its own named subtest. compiler is non-empty only under calibration, where it
// is recorded with the sample; the arms themselves do not branch on it.
func rcRunArms(t *testing.T, compiler string) {
	t.Helper()
	binary := e2eutil.ResolveCapstoneBinary(t).Binary
	for _, arm := range rcArms() {
		arm := arm
		t.Run(arm.name, func(t *testing.T) {
			t.Logf("RC arm %s proves: %s", arm.name, arm.proves)
			if compiler != "" {
				t.Logf("RC arm %s running under calibration compiler=%s", arm.name, compiler)
			}
			arm.run(t, binary)
		})
	}
}
