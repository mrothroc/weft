package e2ehost

import (
	"fmt"
	"math"
	"runtime"
	"slices"
	"strings"
	"time"
)

// CPUCost measures user plus system CPU consumed by a serialized host fixture.
// Start before acquisition; Check after cleanup and all subprocess Wait calls.
// Unrelated processes and time waiting for scheduling or I/O are excluded.
// Concurrent work in this process, and any other children it waits for, is included;
// callers must not run parallel tests inside the measurement interval.
type CPUCost struct {
	start time.Duration
	read  func() (time.Duration, error)
}

// StartCPUCost includes this process and its waited children (recursively, when
// each generation waits). Unwaited or detached descendants are outside its reach.
func StartCPUCost() (*CPUCost, error) { return startCPUCost(processCPUTime) }

func startCPUCost(read func() (time.Duration, error)) (*CPUCost, error) {
	start, err := read()
	if err != nil {
		return nil, fmt.Errorf("start CPU accounting: %w", err)
	}
	return &CPUCost{start: start, read: read}, nil
}

// Elapsed reports the inclusive CPU consumed since this meter started.
func (c *CPUCost) Elapsed() (time.Duration, error) {
	end, err := c.read()
	if err != nil {
		return 0, fmt.Errorf("finish CPU accounting: %w", err)
	}
	cost := end - c.start
	if cost < 0 {
		return cost, fmt.Errorf("invalid CPU accounting: cost=%s", cost)
	}
	return cost, nil
}

// Check returns the measured CPU cost, failing closed on accounting errors.
func (c *CPUCost) Check(limit time.Duration) (time.Duration, error) {
	cost, err := c.Elapsed()
	if err != nil {
		return cost, err
	}
	return cost, checkCPUCost(cost, limit)
}

func checkCPUCost(cost, limit time.Duration) error {
	if cost < 0 || limit <= 0 {
		return fmt.Errorf("invalid CPU accounting: cost=%s limit=%s", cost, limit)
	}
	if cost > limit {
		return fmt.Errorf("CPU cost %.3fs exceeds %.3fs; coverage must not be weakened", cost.Seconds(), limit.Seconds())
	}
	return nil
}

// CheckCalibratedCPU requires any passing workload's double to exceed the limit.
func CheckCalibratedCPU(cost, limit time.Duration) error {
	if err := checkCPUCost(cost, limit); err != nil {
		return err
	}
	if cost <= limit/2 {
		return fmt.Errorf("CPU calibration stale: cost %s is at or below half the limit %s; recalibrate this class", cost, limit)
	}
	return nil
}

type CPUHostClass struct {
	OS          string
	Arch        string
	LogicalCPUs int
	Hardware    string
}

func (h CPUHostClass) String() string {
	return fmt.Sprintf("os=%s arch=%s logical_cpus=%d hardware=%q", h.OS, h.Arch, h.LogicalCPUs, h.Hardware)
}

// RuntimeCPUHostClass retains the observed platform fields even if hardware
// classification is unavailable.
func RuntimeCPUHostClass() (CPUHostClass, error) {
	hardware, err := cpuHardware()
	return CPUHostClass{OS: runtime.GOOS, Arch: runtime.GOARCH, LogicalCPUs: runtime.NumCPU(), Hardware: hardware}, err
}

func linuxCPUHardware(data string) (string, error) {
	fields := []string{"vendor_id", "cpu family", "model", "stepping", "model name"}
	var hardware string
	for _, block := range strings.Split(data, "\n\n") {
		values := make(map[string]string, len(fields)+1)
		for line := range strings.SplitSeq(block, "\n") {
			field, value, ok := strings.Cut(line, ":")
			field = strings.TrimSpace(field)
			if !ok || (field != "processor" && !slices.Contains(fields, field)) {
				continue
			}
			if _, exists := values[field]; exists {
				return "", fmt.Errorf("duplicate CPU identity field %q", field)
			}
			values[field] = strings.TrimSpace(value)
		}
		processor, ok := values["processor"]
		if !ok {
			continue
		}
		for _, field := range fields {
			if values[field] == "" {
				return "", fmt.Errorf("processor %q CPU identity missing %q", processor, field)
			}
		}
		cpu := fmt.Sprintf("vendor_id=%s cpu_family=%s model=%s stepping=%s model_name=%s",
			values["vendor_id"], values["cpu family"], values["model"], values["stepping"], values["model name"])
		if hardware != "" && hardware != cpu {
			return "", fmt.Errorf("conflicting CPU identities %q and %q", hardware, cpu)
		}
		hardware = cpu
	}
	if hardware == "" {
		return "", fmt.Errorf("no CPU identity in /proc/cpuinfo")
	}
	return hardware, nil
}

type CPUCalibrationSample struct {
	CPU   time.Duration
	Wall  time.Duration
	Load1 float64
}

type CPUCalibration struct {
	Host     CPUHostClass
	Compiler string
	Date     string
	Revision string
	Samples  [3]CPUCalibrationSample
}

// RunCalibratedCPU reports unavailable calibration and still runs the workload.
// A zero limit means the host was not admitted. Once a host is admitted, a
// stale or invalid active record refuses the run.
func RunCalibratedCPU(records []CPUCalibration, host CPUHostClass, compiler string, probeErr error, report func(string), run func(CPUCalibration, time.Duration)) error {
	if probeErr != nil || !slices.ContainsFunc(records, func(row CPUCalibration) bool { return row.Host == host }) {
		reason := "no calibration for this host class"
		if probeErr != nil {
			reason = probeErr.Error()
		}
		report(fmt.Sprintf("AH AFFORDABILITY SKIPPED: %s compiler=%s: %s; affordability was not enforced. To collect samples, set WEFT_AH_CPU_CALIBRATE=1 for the complete TestAHCapstone run.",
			host, compiler, reason))
		run(CPUCalibration{}, 0)
		return nil
	}

	seen := make(map[CPUHostClass]bool, len(records))
	var selected CPUCalibration
	var limit time.Duration
	for _, row := range records {
		if seen[row.Host] {
			return fmt.Errorf("duplicate CPU calibration for %s", row.Host)
		}
		seen[row.Host] = true
		if row.Compiler != compiler {
			return fmt.Errorf("CPU calibration has stale compiler for %s: recorded=%s running=%s; recalibrate all active classes",
				row.Host, row.Compiler, compiler)
		}
		if row.Revision == "" || row.Date == "" {
			return fmt.Errorf("CPU calibration missing source provenance for %s", row.Host)
		}
		derived, err := row.Limit()
		if err != nil {
			return fmt.Errorf("CPU calibration for %s: %w", row.Host, err)
		}
		if row.Host == host {
			selected, limit = row, derived
		}
	}
	run(selected, limit)
	return nil
}

// Limit derives the rounded CPU limit and checks that the measured spread
// leaves room to reject double even for the least expensive sample.
func (c CPUCalibration) Limit() (time.Duration, error) {
	smallest, largest := c.Samples[0].CPU, c.Samples[0].CPU
	for _, sample := range c.Samples {
		if sample.CPU <= 0 {
			return 0, fmt.Errorf("invalid CPU calibration sample: %s", sample.CPU)
		}
		smallest = min(smallest, sample.CPU)
		largest = max(largest, sample.CPU)
	}
	half := largest/2 + largest%2
	if largest > math.MaxInt64-half {
		return 0, fmt.Errorf("CPU calibration limit overflows for sample %s", largest)
	}
	limit := largest + half
	if remainder := limit % time.Second; remainder != 0 {
		rounding := time.Second - remainder
		if limit > math.MaxInt64-rounding {
			return 0, fmt.Errorf("rounded CPU calibration limit overflows for sample %s", largest)
		}
		limit += rounding
	}
	if smallest <= limit/2 {
		return 0, fmt.Errorf("CPU calibration limit %s reaches double the smallest sample %s", limit, smallest)
	}
	return limit, nil
}
