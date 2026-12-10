package cliartifact

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

// proofMetricsEnv names a file that receives one JSON line per test process
// when its artifact run ends: the proof counters and every compile taken under
// the shared compile lock, with its wait and hold time. It is a measurement
// hook only; unset, nothing is recorded beyond the counters.
const proofMetricsEnv = "WEFT_CLIARTIFACT_PROOF_METRICS"

// compileRecord is one compile under the shared compile lock.
type compileRecord struct {
	Site      string   `json:"site"`
	Target    string   `json:"target"`
	Overlay   []string `json:"overlay,omitempty"`
	WaitNanos int64    `json:"wait_ns"`
	HoldNanos int64    `json:"hold_ns"`
}

var compileLog struct {
	sync.Mutex
	records []compileRecord
}

// lockCompile takes the shared compile lock and returns its release, which
// records how long the caller waited for the lock and how long it held it.
func lockCompile(site, target string, overlay []string) (release func()) {
	start := time.Now()
	artifacts.compileMu.Lock()
	acquired := time.Now()
	wait := acquired.Sub(start).Nanoseconds()
	proofMetrics.compileWaitNanos.Add(wait)
	return func() {
		hold := time.Since(acquired).Nanoseconds()
		artifacts.compileMu.Unlock()
		proofMetrics.compileHoldNanos.Add(hold)
		names := append([]string(nil), overlay...)
		sort.Strings(names)
		compileLog.Lock()
		compileLog.records = append(compileLog.records, compileRecord{Site: site, Target: target, Overlay: names, WaitNanos: wait, HoldNanos: hold})
		compileLog.Unlock()
	}
}

// commandTarget names a go command's package and overlay sources for the log.
func commandTarget(args []string) (string, []string) {
	target := ""
	if len(args) > 0 {
		target = args[len(args)-1]
	}
	var overlay []string
	for n := 0; n+1 < len(args); n++ {
		if args[n] == "-overlay" {
			if raw, err := os.ReadFile(args[n+1]); err == nil {
				var config struct{ Replace map[string]string }
				if json.Unmarshal(raw, &config) == nil {
					for source := range config.Replace {
						overlay = append(overlay, source)
					}
				}
			}
		}
	}
	return target, overlay
}

// writeProofMetrics appends this process's measurement line to the file named
// by proofMetricsEnv, if any.
func writeProofMetrics(packageRoot string) {
	path := os.Getenv(proofMetricsEnv)
	if path == "" {
		return
	}
	compileLog.Lock()
	records := append([]compileRecord(nil), compileLog.records...)
	compileLog.Unlock()
	line := struct {
		PID              int             `json:"pid"`
		Root             string          `json:"root"`
		Args             string          `json:"args"`
		Compiles         int64           `json:"compiles"`
		CompileWaitNanos int64           `json:"compile_wait_ns"`
		CompileHoldNanos int64           `json:"compile_hold_ns"`
		KeyWaits         int64           `json:"key_waits"`
		KeyWaitNanos     int64           `json:"key_wait_ns"`
		Records          []compileRecord `json:"records"`
	}{os.Getpid(), packageRoot, strings.Join(os.Args[1:], " "), proofMetrics.compiles.Load(), proofMetrics.compileWaitNanos.Load(), proofMetrics.compileHoldNanos.Load(), proofMetrics.keyWaits.Load(), proofMetrics.keyWaitNanos.Load(), records}
	raw, err := json.Marshal(line)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cliartifact proof metrics:", err)
		return
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600) // #nosec G304 G703 -- an operator-named measurement file.
	if err != nil {
		fmt.Fprintln(os.Stderr, "cliartifact proof metrics:", err)
		return
	}
	defer func() { _ = f.Close() }()
	if _, err = f.Write(append(raw, '\n')); err != nil {
		fmt.Fprintln(os.Stderr, "cliartifact proof metrics:", err)
	}
}
