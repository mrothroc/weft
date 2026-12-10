package mcp

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// TestDispatchConfigSnapshot_NilSourceUsesBootValues pins the compatibility
// contract: with no source wired the snapshot is exactly the boot values, so
// every existing caller and test behaves as before this source existed.
func TestDispatchConfigSnapshot_NilSourceUsesBootValues(t *testing.T) {
	tool := NewDaemonTool(nil)
	tool.dispatch.allowCrossDirectory = false
	tool.dispatch.executionTimeout = 90 * time.Second

	snap, err := tool.dispatchConfigSnapshot()
	if err != nil {
		t.Fatalf("nil source returned an error: %v", err)
	}
	if snap.AllowCrossDirectory {
		t.Error("AllowCrossDirectory = true, want the boot value false")
	}
	if snap.ExecutionTimeout != 90*time.Second {
		t.Errorf("ExecutionTimeout = %v, want 90s", snap.ExecutionTimeout)
	}
}

// TestDispatchConfigSnapshot_SourceValueWins proves the freshly re-read value
// governs this dispatch, not the boot value.
func TestDispatchConfigSnapshot_SourceValueWins(t *testing.T) {
	tool := NewDaemonTool(nil)
	tool.dispatch.allowCrossDirectory = false
	tool.dispatch.executionTimeout = 90 * time.Second
	tool.dispatch.dispatchConfigSource = func() (DispatchConfigSnapshot, error) {
		return DispatchConfigSnapshot{AllowCrossDirectory: true, ExecutionTimeout: 7 * time.Minute}, nil
	}

	snap, err := tool.dispatchConfigSnapshot()
	if err != nil {
		t.Fatalf("snapshot error: %v", err)
	}
	if !snap.AllowCrossDirectory {
		t.Error("AllowCrossDirectory = false, want the re-read true")
	}
	if snap.ExecutionTimeout != 7*time.Minute {
		t.Errorf("ExecutionTimeout = %v, want 7m", snap.ExecutionTimeout)
	}
}

// TestDispatchConfigSnapshot_SourceErrorRefuses is the fail-closed rule:
// inability to evaluate a permission is not a pass. The error names daemon.yaml
// so the operator knows what to fix.
func TestDispatchConfigSnapshot_SourceErrorRefuses(t *testing.T) {
	tool := NewDaemonTool(nil)
	sentinel := errors.New("yaml: line 2: mapping values are not allowed")
	tool.dispatch.dispatchConfigSource = func() (DispatchConfigSnapshot, error) {
		return DispatchConfigSnapshot{}, sentinel
	}

	_, err := tool.dispatchConfigSnapshot()
	if err == nil {
		t.Fatal("source error produced no error; want a refusal")
	}
	if !errors.Is(err, sentinel) {
		t.Errorf("error %v does not wrap the source error", err)
	}
	if !strings.Contains(err.Error(), "daemon.yaml") {
		t.Errorf("error %q does not name daemon.yaml", err)
	}
	if !strings.Contains(err.Error(), "refusing") {
		t.Errorf("error %q does not say the dispatch is refused", err)
	}
}

// TestExecutionTimeoutContractStringFor_NonPositiveUsesDefault pins the ONE
// producer: a snapshot with an unset (zero) timeout still yields the documented
// default rather than removing the cap.
func TestExecutionTimeoutContractStringFor_NonPositiveUsesDefault(t *testing.T) {
	if got, want := executionTimeoutContractStringFor(0), defaultExecutionTimeout.String(); got != want {
		t.Errorf("zero timeout = %q, want default %q", got, want)
	}
	if got, want := executionTimeoutContractStringFor(-time.Second), defaultExecutionTimeout.String(); got != want {
		t.Errorf("negative timeout = %q, want default %q", got, want)
	}
	if got, want := executionTimeoutContractStringFor(90*time.Second), "1m30s"; got != want {
		t.Errorf("90s timeout = %q, want %q", got, want)
	}
}

// TestNewDaemonToolWithDeps_WiresDispatchConfigSource pins the production wire:
// the source handed in through DaemonToolDeps is the one each dispatch consults.
// Without it the tool silently keeps the boot values, which is the defect.
func TestNewDaemonToolWithDeps_WiresDispatchConfigSource(t *testing.T) {
	calls := 0
	tool := NewDaemonToolWithDeps(nil, DaemonToolDeps{ProjectRoot: t.TempDir(),
		ExecutionTimeout: 90 * time.Second,
		DispatchConfigSource: func() (DispatchConfigSnapshot, error) {
			calls++
			return DispatchConfigSnapshot{AllowCrossDirectory: false, ExecutionTimeout: 7 * time.Minute}, nil
		},
	})

	snap, err := tool.dispatchConfigSnapshot()
	if err != nil {
		t.Fatalf("snapshot error: %v", err)
	}
	if calls != 1 {
		t.Fatalf("source calls = %d, want 1: DaemonToolDeps.DispatchConfigSource is not wired into the tool", calls)
	}
	if snap.ExecutionTimeout != 7*time.Minute || snap.AllowCrossDirectory {
		t.Fatalf("snapshot = %+v, want the source's {false 7m}, not the boot values", snap)
	}
}
