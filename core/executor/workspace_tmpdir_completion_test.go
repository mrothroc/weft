package executor

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTmpdirCleanupRetainsLateWrite(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	tmp, err := os.MkdirTemp(t.TempDir(), "private-")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", tmp)
	t.Setenv("TMP", tmp)
	t.Setenv("TEMP", tmp)
	t.Setenv("WEFT_RUNTIME_DIR", tmp)

	p := NewTmpdirProvisioner()
	ref := LeaseRef{Token: "tmpdir-cleanup-token", Generation: "1"}
	ws, err := p.Provision(t.Context(), ProvisionOpts{TaskID: "tmpdir-cleanup", Lease: ref})
	if err != nil {
		t.Fatal(err)
	}
	result := RunResult{Success: true, Completion: &CompletionSummary{}}
	if err := CaptureCompletionWorkspaceResult(t.Context(), ws, ref, &result); err != nil {
		t.Fatalf("capture clean workspace: %v", err)
	}

	lateFile := filepath.Join(ws.RootDir, ".late-write")
	const lateContent = "written after capture\n"
	if err := os.WriteFile(lateFile, []byte(lateContent), 0600); err != nil {
		t.Fatal(err)
	}
	if err := p.Cleanup(t.Context(), ws); err == nil {
		t.Error("Cleanup allowed removal after a write invalidated the completion capture")
	}
	if data, err := os.ReadFile(lateFile); err != nil || string(data) != lateContent {
		t.Errorf("Cleanup discarded the late write: content=%q err=%v", data, err)
	}
}
