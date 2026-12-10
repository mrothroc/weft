package cliartifact

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCompileProofMetricsReport(t *testing.T) {
	const childEnv = "GO_WEFT_TEST_COMPILE_METRICS_CHILD"
	const run = "-test.run=^TestCompileProofMetricsReport$"
	const site = "metrics-control"
	const target = "./fixture"
	overlay := []string{"b.go", "a.go"}
	switch os.Getenv(childEnv) {
	case "enabled", "disabled":
		_, present := os.LookupEnv(proofMetricsEnv)
		if present != (os.Getenv(childEnv) == "enabled") {
			t.Fatal("metrics opt-in environment mismatch")
		}
		release := lockCompile(site, target, overlay)
		time.Sleep(time.Millisecond)
		release()
		return
	}

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	newChild := func(mode, path string) *exec.Cmd {
		cmd := exec.CommandContext(t.Context(), self, run)
		cmd.Env = slices.DeleteFunc(os.Environ(), func(entry string) bool {
			key, _, _ := strings.Cut(entry, "=")
			return environmentNameEqual(key, proofMetricsEnv, runtime.GOOS)
		})
		cmd.Env = replaceEnv(cmd.Env, childEnv, mode)
		if path != "" {
			cmd.Env = replaceEnv(cmd.Env, proofMetricsEnv, path)
		}
		return cmd
	}
	path := filepath.Join(t.TempDir(), "metrics.jsonl")
	children := []*exec.Cmd{newChild("enabled", path), newChild("enabled", path)}
	output := make([]bytes.Buffer, len(children))
	for i, cmd := range children {
		cmd.Stdout, cmd.Stderr = &output[i], &output[i]
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if cmd.ProcessState == nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
		})
	}
	wantPIDs := map[int]bool{}
	for i, cmd := range children {
		if err := cmd.Wait(); err != nil {
			t.Fatalf("report child: %v\n%s", err, &output[i])
		}
		wantPIDs[cmd.Process.Pid] = true
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(raw, []byte("\n"))
	if len(lines) != len(children)+1 || len(lines[len(lines)-1]) != 0 {
		t.Fatalf("expected two complete JSON lines: %q", raw)
	}
	for _, line := range lines[:len(children)] {
		var row struct {
			PID              int             `json:"pid"`
			Root             string          `json:"root"`
			Args             string          `json:"args"`
			Compiles         int64           `json:"compiles"`
			CompileWaitNanos int64           `json:"compile_wait_ns"`
			CompileHoldNanos int64           `json:"compile_hold_ns"`
			KeyWaits         int64           `json:"key_waits"`
			KeyWaitNanos     int64           `json:"key_wait_ns"`
			Records          []compileRecord `json:"records"`
		}
		if err := json.Unmarshal(line, &row); err != nil {
			t.Fatal(err)
		}
		if !wantPIDs[row.PID] || row.Root != artifacts.root || row.Args != run ||
			row.Compiles != 0 || row.KeyWaits != 0 || row.KeyWaitNanos != 0 || len(row.Records) != 1 {
			t.Fatalf("unexpected metrics row: %s", line)
		}
		delete(wantPIDs, row.PID)
		record := row.Records[0]
		if record.Site != site || record.Target != target || !slices.Equal(record.Overlay, []string{"a.go", "b.go"}) ||
			record.WaitNanos < 0 || record.HoldNanos <= 0 ||
			row.CompileWaitNanos != record.WaitNanos || row.CompileHoldNanos != record.HoldNanos {
			t.Fatalf("unexpected compile record or totals: %s", line)
		}
	}
	private := t.TempDir()
	cmd := newChild("disabled", "")
	cmd.Env = replaceEnv(cmd.Env, "TMPDIR", private)
	cmd.Env = replaceEnv(cmd.Env, "TMP", private)
	cmd.Env = replaceEnv(cmd.Env, "TEMP", private)
	out, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "PASS" {
		t.Fatalf("disabled metrics child: %v\n%s", err, out)
	}
	entries, err := os.ReadDir(private)
	if err != nil || len(entries) != 0 {
		t.Fatalf("disabled metrics child left output: %v, %v", entries, err)
	}
}
