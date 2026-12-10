//go:build darwin

package runtimepath

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/procidentity"
)

const forkedParentHelperEnv = "WEFT_RUNTIMEPATH_FORKED_PARENT_HELPER"

type forkedParentReport struct {
	ParentNeverExecuted bool         `json:"parent_never_executed"`
	Record              *OwnerRecord `json:"record,omitempty"`
	Error               string       `json:"error,omitempty"`
}

// TestRegisterOwnerUnderForkedParent runs the registration as the child of a
// subshell: `( command; ... )` forks the shell and that fork never execs, which
// is what a first-time user gets from `(cd project && weft tasks dispatch ...)`.
func TestRegisterOwnerUnderForkedParent(t *testing.T) {
	if root := os.Getenv(forkedParentHelperEnv); root != "" {
		forkedParentHelper(root)
		return
	}
	root := filepath.Join(t.TempDir(), "runtime")
	target := "workspaces/" + strings.Repeat("a", 64) + "/" + strings.Repeat("b", 32)
	if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(target)), 0700); err != nil {
		t.Fatal(err)
	}
	// The trailing command keeps the subshell from exec'ing the helper in place.
	// #nosec G702 -- A fixed script re-execs this test binary; its path is a separate argument, never script text.
	command := exec.CommandContext(t.Context(), "/bin/sh", "-c", `( "$0" -test.run='^TestRegisterOwnerUnderForkedParent$' -test.count=1; : )`, os.Args[0])
	command.Env = append(os.Environ(), forkedParentHelperEnv+"="+root)
	command.Stderr = os.Stderr
	started := time.Now()
	out, err := command.Output()
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("helper: %v\n%s", err, out)
	}
	var report forkedParentReport
	line, _, _ := strings.Cut(string(out), "\n")
	if err := json.Unmarshal([]byte(line), &report); err != nil {
		t.Fatalf("helper report %q: %v", out, err)
	}
	if !report.ParentNeverExecuted {
		t.Fatalf("fixture control: the helper's parent had executed, so this run proves nothing: %+v", report)
	}
	if report.Error != "" {
		t.Fatalf("registration under a never-executed parent failed after %s: %s", elapsed, report.Error)
	}
	if report.Record == nil || report.Record.ParentPID <= 1 || report.Record.Parent != nil {
		t.Fatalf("a never-executed parent must be recorded by pid only: %+v", report.Record)
	}
}

func forkedParentHelper(root string) {
	report := forkedParentReport{}
	_, err := procidentity.Probe(os.Getppid())
	report.ParentNeverExecuted = errors.Is(err, procidentity.ErrProcessNotExec)
	layout, err := Resolve(root, "")
	if err == nil {
		var registration *OwnerRegistration
		target := "workspaces/" + strings.Repeat("a", 64) + "/" + strings.Repeat("b", 32)
		registration, err = RegisterOwner(context.Background(), layout, OwnerTarget{Kind: OwnerWorkspace, Path: target})
		if err == nil {
			report.Record = &registration.view.Record
		}
	}
	if err != nil {
		report.Error = err.Error()
	}
	data, _ := json.Marshal(report)
	_, _ = os.Stdout.Write(append(data, '\n'))
	os.Exit(0)
}
