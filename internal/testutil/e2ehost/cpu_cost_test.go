package e2ehost

import (
	"bufio"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCPUCostAccounting(t *testing.T) {
	for _, work := range []time.Duration{100 * time.Millisecond, 200 * time.Millisecond} {
		t.Run(work.String(), func(t *testing.T) {
			// Inject cumulative CPU counters: arbitrary scheduling delays and
			// unrelated host work cannot affect these inputs. No wall clock is read.
			now := 3 * time.Second
			meter, err := startCPUCost(func() (time.Duration, error) { return now, nil })
			if err != nil {
				t.Fatal(err)
			}
			now += work
			cost, err := meter.Check(150 * time.Millisecond)
			if cost != work || (err != nil) != (work > 150*time.Millisecond) {
				t.Fatalf("work=%s cost=%s check=%v", work, cost, err)
			}
			t.Logf("work=%s cost=%s check=%v", work, cost, err)
		})
	}
	t.Run("source_errors", func(t *testing.T) {
		failure := errors.New("accounting unavailable")
		var readErr error
		read := func() (time.Duration, error) { return time.Second, readErr }
		meter, err := startCPUCost(read)
		if err != nil {
			t.Fatal(err)
		}
		readErr = failure
		if _, err := meter.Check(time.Second); !errors.Is(err, failure) {
			t.Fatalf("finish error lost: %v", err)
		}
		if _, err := startCPUCost(read); !errors.Is(err, failure) {
			t.Fatalf("start error lost: %v", err)
		}
	})
	t.Run("invalid_counters", func(t *testing.T) {
		now := time.Second
		meter, err := startCPUCost(func() (time.Duration, error) { return now, nil })
		if err != nil {
			t.Fatal(err)
		}
		now = 0
		if _, err := meter.Check(time.Second); err == nil {
			t.Fatal("decreasing counter accepted")
		}
		now = time.Second
		if _, err := meter.Check(0); err == nil {
			t.Fatal("invalid limit accepted")
		}
	})
}

func TestCPUCalibration(t *testing.T) {
	const compiler = "go1.27.3"
	linux := CPUHostClass{OS: "linux", Arch: "amd64", LogicalCPUs: 8, Hardware: "linux fixture"}
	mac := CPUHostClass{OS: "darwin", Arch: "arm64", LogicalCPUs: 10, Hardware: "mac fixture"}
	records := []CPUCalibration{
		{Host: linux, Compiler: compiler, Revision: "source", Date: "2026-11-21",
			Samples: [3]CPUCalibrationSample{{CPU: 99 * time.Second}, {CPU: 100*time.Second + time.Millisecond}, {CPU: 98 * time.Second}}},
		{Host: mac, Compiler: compiler, Revision: "source", Date: "2026-11-21",
			Samples: [3]CPUCalibrationSample{{CPU: 50 * time.Second}, {CPU: 49 * time.Second}, {CPU: 48 * time.Second}}},
	}
	for i, want := range []time.Duration{151 * time.Second, 75 * time.Second} {
		record := records[i]
		t.Run(record.Host.OS, func(t *testing.T) {
			limit, err := record.Limit()
			if err != nil || limit != want {
				t.Fatalf("derived limit=%v, err=%v, want %v", limit, err, want)
			}
			for _, sample := range record.Samples {
				if err := CheckCalibratedCPU(sample.CPU, limit); err != nil {
					t.Errorf("baseline %v: %v", sample.CPU, err)
				}
				if err := CheckCalibratedCPU(2*sample.CPU, limit); err == nil || !strings.Contains(err.Error(), "exceeds") {
					t.Errorf("doubled measured CPU %v: %v", 2*sample.CPU, err)
				}
			}
			for _, cost := range []time.Duration{limit/2 + 1, limit} {
				if err := CheckCalibratedCPU(cost, limit); err != nil {
					t.Errorf("in-band cost %v: %v", cost, err)
				}
			}
			if err := CheckCalibratedCPU(limit/2, limit); err == nil || !strings.Contains(err.Error(), "stale") {
				t.Errorf("lower boundary: %v", err)
			}
			if err := CheckCalibratedCPU(limit+1, limit); err == nil || !strings.Contains(err.Error(), "exceeds") {
				t.Errorf("above upper boundary: %v", err)
			}
		})
	}
	for _, tc := range []struct {
		name string
		cpu  time.Duration
	}{
		{"missing_sample", 0},
		{"negative_sample", -time.Second},
		{"spread", 75 * time.Second},
		{"overflow", time.Duration(1<<63 - 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := records[0]
			record.Samples[2].CPU = tc.cpu
			if limit, err := record.Limit(); err == nil {
				t.Fatalf("accepted invalid calibration with limit %s", limit)
			}
		})
	}
}

func TestCPUCalibrationAdmission(t *testing.T) {
	const compiler = "go1.27.3"
	linux := CPUHostClass{OS: "linux", Arch: "amd64", LogicalCPUs: 8, Hardware: "linux fixture"}
	mac := CPUHostClass{OS: "darwin", Arch: "arm64", LogicalCPUs: 10, Hardware: "mac fixture"}
	unknown := CPUHostClass{OS: "darwin", Arch: "arm64", LogicalCPUs: 10, Hardware: "unmeasured fixture"}
	linuxRow := cpuCalibrationFixture(linux, compiler)
	macRow := cpuCalibrationFixture(mac, compiler)
	stale := cpuCalibrationFixture(mac, "go1.27.2")
	bad := cpuCalibrationFixture(linux, compiler)
	bad.Samples[0].CPU = 0
	for _, tc := range []struct {
		name      string
		host      CPUHostClass
		probeErr  error
		records   []CPUCalibration
		wantLimit time.Duration
		wantError string
	}{
		{name: "uncalibrated_verdicts", host: unknown, records: []CPUCalibration{linuxRow, stale}},
		{name: "ambiguous_identity", host: linux, probeErr: errors.New("conflicting CPU identities"), records: []CPUCalibration{linuxRow}},
		{name: "admitted", host: linux, records: []CPUCalibration{linuxRow, macRow}, wantLimit: 150 * time.Second},
		{name: "stale_pin", host: mac, records: []CPUCalibration{linuxRow, stale}, wantError: "stale compiler"},
		{name: "stale_other_class", host: linux, records: []CPUCalibration{linuxRow, stale}, wantError: "stale compiler"},
		{name: "duplicate", host: linux, records: []CPUCalibration{linuxRow, linuxRow}, wantError: "duplicate"},
		{name: "invalid_record", host: linux, records: []CPUCalibration{bad}, wantError: "invalid CPU calibration sample"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls, verdicts int
			var messages []string
			err := RunCalibratedCPU(tc.records, tc.host, compiler, tc.probeErr,
				func(message string) { messages = append(messages, message) },
				func(_ CPUCalibration, limit time.Duration) {
					calls++
					if limit != tc.wantLimit {
						t.Errorf("limit = %s, want %s", limit, tc.wantLimit)
					}
					for range 9 {
						verdicts++
					}
				},
			)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) || calls != 0 || len(messages) != 0 {
					t.Fatalf("want refusal %q with no skip: err=%v calls=%d messages=%q", tc.wantError, err, calls, messages)
				}
				return
			}
			if err != nil || calls != 1 || verdicts != 9 {
				t.Fatalf("want one full verdict run: err=%v calls=%d verdicts=%d", err, calls, verdicts)
			}
			if tc.wantLimit != 0 {
				if len(messages) != 0 {
					t.Fatalf("admitted host emitted skip: %q", messages)
				}
				return
			}
			if len(messages) != 1 {
				t.Fatalf("expected one loud skip with verdicts=%d, got %q", verdicts, messages)
			}
			for _, want := range []string{"AH AFFORDABILITY SKIPPED", tc.host.String(), compiler, "affordability was not enforced", "WEFT_AH_CPU_CALIBRATE=1"} {
				if !strings.Contains(messages[0], want) {
					t.Errorf("skip %q missing %q", messages[0], want)
				}
			}
			if tc.probeErr != nil && !strings.Contains(messages[0], tc.probeErr.Error()) {
				t.Errorf("skip %q missing identity error %q", messages[0], tc.probeErr)
			}
			t.Log(messages[0])
		})
	}
}

func cpuCalibrationFixture(host CPUHostClass, compiler string) CPUCalibration {
	return CPUCalibration{Host: host, Compiler: compiler, Revision: "source", Date: "2026-11-21",
		Samples: [3]CPUCalibrationSample{{CPU: 98 * time.Second}, {CPU: 99 * time.Second}, {CPU: 100 * time.Second}}}
}

func TestCPUCalibrationReplay(t *testing.T) {
	const compiler = "go1.27.3"
	host := CPUHostClass{OS: runtime.GOOS, Arch: runtime.GOARCH, LogicalCPUs: 8, Hardware: "injected replay fixture"}
	work := 100 * time.Second
	if os.Getenv("WEFT_TEST_CPU_ROLE") == "calibration-doubled" {
		work *= 2
	}
	err := RunCalibratedCPU([]CPUCalibration{cpuCalibrationFixture(host, compiler)}, host, compiler, nil,
		func(message string) { t.Fatal(message) },
		func(_ CPUCalibration, limit time.Duration) {
			var observed time.Duration
			meter, err := startCPUCost(func() (time.Duration, error) { return observed, nil })
			if err != nil {
				t.Fatal(err)
			}
			observed += work
			cost, err := meter.Elapsed()
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("injected measured CPU: host=%s compiler=%s cost=%s limit=%s", host, compiler, cost, limit)
			if err := CheckCalibratedCPU(cost, limit); err != nil {
				t.Fatalf("AH affordability gate: %v", err)
			}
		},
	)
	if err != nil {
		t.Fatal(err)
	}
}

func TestLinuxCPUCalibrationIdentity(t *testing.T) {
	const cpu = "vendor_id: AuthenticAMD\ncpu family: 23\nmodel: 49\nmodel name: AMD EPYC 7B12\nstepping: 0"
	const want = "vendor_id=AuthenticAMD cpu_family=23 model=49 stepping=0 model_name=AMD EPYC 7B12"
	if got, err := linuxCPUHardware("processor: 0\n" + cpu + "\n\nprocessor: 1\n" + cpu); got != want || err != nil {
		t.Fatalf("consistent hardware = %q, %v, want %q", got, err, want)
	}
	for _, blob := range []string{"", "processor: 0\nmodel: 49", "processor: 0\n" + cpu + "\nmodel: 55",
		"processor: 0\n" + cpu + "\n\nprocessor: 1\n" + strings.Replace(cpu, "49", "55", 1)} {
		if got, err := linuxCPUHardware(blob); err == nil {
			t.Errorf("accepted malformed or mixed CPU records as %q", got)
		}
	}
}

func TestRuntimeCPUCalibrationIdentity(t *testing.T) {
	host, err := RuntimeCPUHostClass()
	if host.OS != runtime.GOOS || host.Arch != runtime.GOARCH || host.LogicalCPUs != runtime.NumCPU() {
		t.Fatalf("wrong native platform: %s", host)
	}
	if err == nil && host.Hardware == "" {
		t.Fatal("native probe returned an empty hardware signature")
	}
	t.Logf("native identity %s compiler=%s probe_error=%v", host, runtime.Version(), err)
}

// The hog is a sibling of the measured process, just like unrelated host work.
// It uses one goroutine for at most two seconds, never machine-wide load.
func TestCPUCostUnderContention(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("rusage accounting requires darwin or linux")
	}
	baseline := cpuFixtureCost(t)
	hog := cpuFixtureCommand(t, "hog")
	out, err := hog.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := hog.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = hog.Process.Kill()
		_ = hog.Wait()
	})
	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("hog readiness: %q %v", line, err)
	}
	loaded := cpuFixtureCost(t)
	// Small process startup/GC variation is permitted; injected counters above
	// prove the exact boundary and the rejection of doubled workload.
	tolerance := baseline/2 + 20*time.Millisecond
	if delta := loaded - baseline; delta > tolerance || delta < -tolerance {
		t.Fatalf("CPU changed under sibling contention: baseline=%s loaded=%s tolerance=%s", baseline, loaded, tolerance)
	}
	t.Logf("baseline=%s sibling-hog=%s tolerance=%s", baseline, loaded, tolerance)
}

func cpuFixtureCommand(t *testing.T, role string) *exec.Cmd {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, binary, "-test.run=^TestCPUCostProcess$")
	cmd.Env = append(os.Environ(), "WEFT_TEST_CPU_ROLE="+role)
	return cmd
}

func cpuFixtureCost(t *testing.T) time.Duration {
	t.Helper()
	out, err := cpuFixtureCommand(t, "measure").CombinedOutput()
	if err != nil {
		t.Fatalf("CPU fixture: %v\n%s", err, out)
	}
	nanos, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil || nanos < int64(20*time.Millisecond) {
		t.Fatalf("child/grandchild CPU not accounted: %q %v", out, err)
	}
	return time.Duration(nanos)
}

func TestCPUCostProcess(t *testing.T) {
	switch os.Getenv("WEFT_TEST_CPU_ROLE") {
	case "":
		return
	case "measure":
		meter, err := StartCPUCost()
		if err != nil {
			t.Fatal(err)
		}
		// A second generation checks recursive accounting after Wait.
		if out, err := cpuFixtureCommand(t, "relay").CombinedOutput(); err != nil {
			t.Fatalf("relay: %v %s", err, out)
		}
		cost, err := meter.Check(time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Println(int64(cost))
	case "relay":
		if out, err := cpuFixtureCommand(t, "burn").CombinedOutput(); err != nil {
			t.Fatalf("burn: %v %s", err, out)
		}
	case "burn":
		value := [32]byte{}
		for range 2_000_000 {
			value = sha256.Sum256(value[:])
		}
		runtime.KeepAlive(value)
	case "hog":
		fmt.Println("ready")
		deadline := time.Now().Add(2 * time.Second)
		value := [32]byte{}
		for time.Now().Before(deadline) {
			value = sha256.Sum256(value[:])
		}
		runtime.KeepAlive(value)
	default:
		t.Fatal("unknown CPU fixture role")
	}
	os.Exit(0)
}
