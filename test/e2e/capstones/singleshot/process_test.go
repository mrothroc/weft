//go:build darwin || linux

package singleshot

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/procidentity"
)

// processRow is the census identity a leftover-process assertion compares:
// a PID is only meaningful together with its start time, because the kernel
// reuses PIDs after exit.
type processRow struct {
	PID   int    `json:"pid"`
	Birth string `json:"birth"`
}

func toRows(rows []execproc.ProcessIdentity) []processRow {
	out := make([]processRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, processRow{PID: row.PID, Birth: row.Birth})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PID < out[j].PID })
	return out
}

// censusRows reads the process table through the same host adapter the ad hoc
// lease tests use. It never fails the test from a goroutine.
func censusRows() ([]execproc.ProcessIdentity, error) {
	return (procidentity.ExecutionProbe{}).Census(context.Background())
}

func processCensus(t *testing.T) []processRow {
	t.Helper()
	rows, err := censusRows()
	if err != nil {
		t.Fatalf("process census: %v", err)
	}
	return toRows(rows)
}

// descendants returns the census rows reachable from root by parent links,
// which attributes a process to this test even after an intervening shell exits.
func descendants(root int, rows []execproc.ProcessIdentity) []execproc.ProcessIdentity {
	owned := map[int]bool{root: true}
	for changed := true; changed; {
		changed = false
		for _, row := range rows {
			if owned[row.ParentPID] && !owned[row.PID] {
				owned[row.PID] = true
				changed = true
			}
		}
	}
	var out []execproc.ProcessIdentity
	for _, row := range rows {
		if owned[row.PID] && row.PID != root {
			out = append(out, row)
		}
	}
	return out
}

// liveRows reports which of the recorded identities are still alive, matched by
// PID AND birth so a reused PID is not mistaken for a survivor.
func liveRows(recorded []processRow) []processRow {
	current, err := censusRows()
	if err != nil {
		return recorded
	}
	present := map[int]string{}
	for _, row := range current {
		if !row.Zombie {
			present[row.PID] = row.Birth
		}
	}
	var live []processRow
	for _, row := range recorded {
		if present[row.PID] == row.Birth {
			live = append(live, row)
		}
	}
	return live
}

func (f *singleShotFixture) writeCensus(t *testing.T, name string, rows []processRow) {
	t.Helper()
	raw, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	singleShotWrite(t, filepath.Join(f.processes, name), string(raw), 0600)
}

// observedDispatch runs one ad hoc dispatch while polling the process tree.
// Every descendant of the CLI is recorded by PID+birth, so after the CLI joins
// the assertion can prove the capstone reaped its own processes without being
// confused by unrelated host activity. The whole-table before/after census is
// written to the scenario's evidence directory for inspection.
func (f *singleShotFixture) observedDispatch(t *testing.T, label string) (string, string, int) {
	t.Helper()
	before := processCensus(t)
	cmd, stop := f.command(t.Context(), f.dispatchArgs()...)
	if err := cmd.Start(); err != nil {
		stop()
		t.Fatalf("start dispatch: %v", err)
	}
	root := cmd.Process.Pid

	recorded := map[int]processRow{}
	stopPoll := make(chan struct{})
	pollDone := make(chan struct{})
	go func() {
		defer close(pollDone)
		ticker := time.NewTicker(15 * time.Millisecond)
		defer ticker.Stop()
		for {
			rows, err := censusRows()
			if err == nil {
				for _, row := range descendants(root, rows) {
					recorded[row.PID] = processRow{PID: row.PID, Birth: row.Birth}
				}
			}
			select {
			case <-stopPoll:
				return
			case <-ticker.C:
			}
		}
	}()

	// Wait joins the stdout and stderr copies before the final process census.
	waitErr := cmd.Wait()
	stop()
	close(stopPoll)
	<-pollDone

	owned := make([]processRow, 0, len(recorded))
	for _, row := range recorded {
		owned = append(owned, row)
	}
	sort.Slice(owned, func(i, j int) bool { return owned[i].PID < owned[j].PID })
	// Positive control: the poller must have actually seen this run's tree, or
	// a green leftover assertion would be vacuous.
	if len(owned) == 0 {
		t.Fatalf("%s: census never observed a descendant of the CLI (pid %d)", label, root)
	}
	f.writeCensus(t, strings.ReplaceAll(label, "/", "_")+".descendants.json", owned)
	f.writeCensus(t, strings.ReplaceAll(label, "/", "_")+".census.before.json", before)
	f.writeCensus(t, strings.ReplaceAll(label, "/", "_")+".census.after.json", processCensus(t))

	deadline := time.Now().Add(10 * time.Second)
	var live []processRow
	for time.Now().Before(deadline) {
		live = liveRows(owned)
		if len(live) == 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(live) != 0 {
		raw, _ := json.Marshal(live)
		t.Errorf("%s: unreaped processes after the run: %s", label, raw)
	}
	t.Logf("%s: observed %d descendant processes, all reaped; census before=%d after=%d", label, len(owned), len(before), len(processCensus(t)))
	return cmd.result(t, waitErr)
}

// censusPositiveControl proves the census can actually detect a live process,
// so a green leftover assertion is not vacuous.
func censusPositiveControl(t *testing.T) {
	t.Helper()
	if len(processCensus(t)) == 0 {
		t.Fatal("process census returned no rows")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	}()
	rows, err := censusRows()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range toRows(rows) {
		if row.PID == cmd.Process.Pid {
			found = true
		}
	}
	if !found {
		t.Fatalf("census missed the live positive control pid %d", cmd.Process.Pid)
	}
}

type dirStamp struct {
	Path    string `json:"path"`
	ModTime string `json:"mod_time"`
}

// treeStamp records names and mtimes for a directory tree. It never reads file
// contents: only directory listings and stat metadata.
func treeStamp(t *testing.T, root string) []dirStamp {
	t.Helper()
	var out []dirStamp
	walk := func(path string, info os.FileInfo, err error) error {
		if err != nil {
			// An unreadable entry is recorded by path only; the comparison then
			// still detects any later change in the listing.
			out = append(out, dirStamp{Path: path})
			return nil
		}
		out = append(out, dirStamp{Path: path, ModTime: info.ModTime().UTC().Format(time.RFC3339Nano)})
		return nil
	}
	if err := filepath.Walk(root, walk); err != nil {
		t.Fatalf("stamp %s: %v", root, err)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// stampDiff reports only the changed/added/removed entries, so a failure names
// the exact path and mtime that moved instead of dumping two 19k-entry trees.
func stampDiff(before, after []dirStamp) []string {
	beforeMap := make(map[string]string, len(before))
	for _, stamp := range before {
		beforeMap[stamp.Path] = stamp.ModTime
	}
	afterMap := make(map[string]string, len(after))
	for _, stamp := range after {
		afterMap[stamp.Path] = stamp.ModTime
	}
	var diff []string
	for _, stamp := range after {
		previous, ok := beforeMap[stamp.Path]
		if !ok {
			diff = append(diff, "added "+stamp.Path)
			continue
		}
		if previous != stamp.ModTime {
			diff = append(diff, stamp.Path+" "+previous+" -> "+stamp.ModTime)
		}
	}
	for _, stamp := range before {
		if _, ok := afterMap[stamp.Path]; !ok {
			diff = append(diff, "removed "+stamp.Path)
		}
	}
	sort.Strings(diff)
	return diff
}
