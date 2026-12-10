package verification

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRunner_BehavioralEcho(t *testing.T) {
	r := NewRunner(10 * time.Second)
	parsed := &ParsedAC{
		Behavioral: []BehavioralCheck{
			{Command: "echo hello", ExpectedExitCode: 0, Description: "echo test"},
		},
	}

	result, err := r.RunAll(context.Background(), parsed, t.TempDir())
	if err != nil {
		t.Fatalf("RunAll: %v", err)
	}
	if result.TotalCount != 1 {
		t.Fatalf("TotalCount = %d, want 1", result.TotalCount)
	}
	if !result.Checks[0].Passed {
		t.Errorf("expected echo to pass, stderr: %s", result.Checks[0].Stderr)
	}
	if result.Checks[0].ExitCode != 0 {
		t.Errorf("ExitCode = %d, want 0", result.Checks[0].ExitCode)
	}
	if result.Checks[0].Stdout != "hello\n" {
		t.Errorf("Stdout = %q, want %q", result.Checks[0].Stdout, "hello\n")
	}
}

// TestRunner_BehavioralQuotedArgsWithSpaces pins that a quoted argument
// containing spaces is passed to the command as a SINGLE argument, not split
// on whitespace. With the old strings.Fields tokenizer, `printf %s "a b c"`
// would be split into [printf, %s, "a, b, c"] — the quotes leak into argv and
// the spaces fracture one logical arg into three. The shell-aware tokenizer
// must yield exactly [printf, %s, a b c].
func TestRunner_BehavioralQuotedArgsWithSpaces(t *testing.T) {
	r := NewRunner(10 * time.Second)
	parsed := &ParsedAC{
		Behavioral: []BehavioralCheck{
			// printf with a literal format and one quoted multi-word arg.
			// If the quoted arg is split, printf receives extra args (or the
			// quotes survive verbatim) and stdout will not equal "a b c".
			{Command: `printf %s "a b c"`, ExpectedExitCode: 0, Description: "quoted arg"},
		},
	}

	result, err := r.RunAll(context.Background(), parsed, t.TempDir())
	if err != nil {
		t.Fatalf("RunAll: %v", err)
	}
	if !result.Checks[0].Passed {
		t.Errorf("expected printf to pass, exit=%d stderr: %s", result.Checks[0].ExitCode, result.Checks[0].Stderr)
	}
	if got := result.Checks[0].Stdout; got != "a b c" {
		t.Errorf("Stdout = %q, want %q (quoted arg must stay one argument)", got, "a b c")
	}
}

// TestRunner_BehavioralSingleQuotedArg pins single-quote support as well, since
// LLM-generated and hand-written ACs use either quote style.
func TestRunner_BehavioralSingleQuotedArg(t *testing.T) {
	r := NewRunner(10 * time.Second)
	parsed := &ParsedAC{
		Behavioral: []BehavioralCheck{
			{Command: `printf %s 'x y z'`, ExpectedExitCode: 0, Description: "single-quoted arg"},
		},
	}

	result, err := r.RunAll(context.Background(), parsed, t.TempDir())
	if err != nil {
		t.Fatalf("RunAll: %v", err)
	}
	if got := result.Checks[0].Stdout; got != "x y z" {
		t.Errorf("Stdout = %q, want %q", got, "x y z")
	}
}

// TestRunner_BehavioralBlankCommand pins that a command made up only of
// whitespace (which tokenizes to zero words) is treated as a no-op pass rather
// than panicking on parts[0]. The old strings.Fields path would index an empty
// slice; the guarded path must not.
func TestRunner_BehavioralBlankCommand(t *testing.T) {
	r := NewRunner(10 * time.Second)
	parsed := &ParsedAC{
		Behavioral: []BehavioralCheck{
			{Command: "   ", ExpectedExitCode: 0, Description: "whitespace-only command"},
		},
	}

	result, err := r.RunAll(context.Background(), parsed, t.TempDir())
	if err != nil {
		t.Fatalf("RunAll: %v", err)
	}
	if !result.Checks[0].Passed {
		t.Errorf("whitespace-only command should be a no-op pass, stderr: %s", result.Checks[0].Stderr)
	}
}

func TestRunner_BehavioralFalse(t *testing.T) {
	r := NewRunner(10 * time.Second)
	parsed := &ParsedAC{
		Behavioral: []BehavioralCheck{
			{Command: "false", ExpectedExitCode: 0, Description: "should fail"},
		},
	}

	result, err := r.RunAll(context.Background(), parsed, t.TempDir())
	if err != nil {
		t.Fatalf("RunAll: %v", err)
	}
	if result.Checks[0].Passed {
		t.Error("expected false command to fail")
	}
	if result.Checks[0].ExitCode != 1 {
		t.Errorf("ExitCode = %d, want 1", result.Checks[0].ExitCode)
	}
}

func TestRunner_StructuralFileExists(t *testing.T) {
	dir := t.TempDir()
	testFile := filepath.Join(dir, "test.go")
	if err := os.WriteFile(testFile, []byte("package main"), 0o644); err != nil {
		t.Fatal(err)
	}

	r := NewRunner(10 * time.Second)
	parsed := &ParsedAC{
		Structural: []StructuralCheck{
			{Type: "file_exists", Target: "test.go"},
		},
	}

	result, err := r.RunAll(context.Background(), parsed, dir)
	if err != nil {
		t.Fatalf("RunAll: %v", err)
	}
	if !result.Checks[0].Passed {
		t.Error("expected file_exists to pass for existing file")
	}
}

func TestRunner_StructuralFileNotExists(t *testing.T) {
	r := NewRunner(10 * time.Second)
	parsed := &ParsedAC{
		Structural: []StructuralCheck{
			{Type: "file_exists", Target: "nonexistent.go"},
		},
	}

	result, err := r.RunAll(context.Background(), parsed, t.TempDir())
	if err != nil {
		t.Fatalf("RunAll: %v", err)
	}
	if result.Checks[0].Passed {
		t.Error("expected file_exists to fail for nonexistent file")
	}
}

func TestRunner_MixedResults(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "exists.go"), []byte("package main"), 0o644); err != nil {
		t.Fatal(err)
	}

	r := NewRunner(10 * time.Second)
	parsed := &ParsedAC{
		Structural: []StructuralCheck{
			{Type: "file_exists", Target: "exists.go"},
			{Type: "file_exists", Target: "missing.go"},
		},
		Behavioral: []BehavioralCheck{
			{Command: "echo ok", ExpectedExitCode: 0, Description: "echo"},
		},
	}

	result, err := r.RunAll(context.Background(), parsed, dir)
	if err != nil {
		t.Fatalf("RunAll: %v", err)
	}
	if result.PassCount != 2 {
		t.Errorf("PassCount = %d, want 2", result.PassCount)
	}
	if result.FailCount != 1 {
		t.Errorf("FailCount = %d, want 1", result.FailCount)
	}
	if result.TotalCount != 3 {
		t.Errorf("TotalCount = %d, want 3", result.TotalCount)
	}
}

func TestRunner_CommandTimeout(t *testing.T) {
	r := NewRunner(100 * time.Millisecond)
	parsed := &ParsedAC{
		Behavioral: []BehavioralCheck{
			{Command: "sleep 10", ExpectedExitCode: 0, Description: "should timeout"},
		},
	}

	result, err := r.RunAll(context.Background(), parsed, t.TempDir())
	if err != nil {
		t.Fatalf("RunAll: %v", err)
	}
	if result.Checks[0].Passed {
		t.Error("expected timeout to fail")
	}
}

func TestRunner_DescriptionOnly(t *testing.T) {
	r := NewRunner(10 * time.Second)
	parsed := &ParsedAC{
		Behavioral: []BehavioralCheck{
			{Description: "Plugin gate coexists with built-in gates"},
		},
	}

	result, err := r.RunAll(context.Background(), parsed, t.TempDir())
	if err != nil {
		t.Fatalf("RunAll: %v", err)
	}
	if !result.Checks[0].Passed {
		t.Error("description-only check should pass")
	}
}

// TestRunner_RunsNoStub pins the contract that RunAll honors the No-stub check
// class. Before the exhaustiveness fix, RunAll silently dropped parsed.NoStub:
// it looped only over Structural and Behavioral, so a stubbed file was never
// flagged and the No-stub criterion was advertised but never verified.
func TestRunner_RunsNoStub(t *testing.T) {
	dir := t.TempDir()
	stubbed := "package main\n\nfunc Do() {\n\t// TODO: implement\n\tpanic(\"not implemented\")\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "stub.go"), []byte(stubbed), 0o644); err != nil {
		t.Fatal(err)
	}
	clean := "package main\n\nfunc Done() int { return 1 }\n"
	if err := os.WriteFile(filepath.Join(dir, "clean.go"), []byte(clean), 0o644); err != nil {
		t.Fatal(err)
	}

	r := NewRunner(10 * time.Second)
	parsed := &ParsedAC{
		NoStub: []NoStubCheck{
			{Description: "No stubs in stub.go", File: "stub.go"},
			{Description: "No stubs in clean.go", File: "clean.go"},
		},
	}

	result, err := r.RunAll(context.Background(), parsed, dir)
	if err != nil {
		t.Fatalf("RunAll: %v", err)
	}
	if result.TotalCount != 2 {
		t.Fatalf("TotalCount = %d, want 2 (NoStub checks must be run)", result.TotalCount)
	}

	var stubEv, cleanEv *Evidence
	for i := range result.Checks {
		switch result.Checks[i].Description {
		case "No stubs in stub.go":
			stubEv = &result.Checks[i]
		case "No stubs in clean.go":
			cleanEv = &result.Checks[i]
		}
	}
	if stubEv == nil || cleanEv == nil {
		t.Fatalf("missing NoStub evidence: stub=%v clean=%v", stubEv, cleanEv)
	}
	if stubEv.CheckType != "no-stub" {
		t.Errorf("stub CheckType = %q, want %q", stubEv.CheckType, "no-stub")
	}
	if stubEv.Passed {
		t.Error("expected stubbed file to FAIL the No-stub check")
	}
	if !cleanEv.Passed {
		t.Errorf("expected clean file to pass the No-stub check, stderr: %s", cleanEv.Stderr)
	}
	if result.FailCount != 1 {
		t.Errorf("FailCount = %d, want 1", result.FailCount)
	}
	if result.PassCount != 1 {
		t.Errorf("PassCount = %d, want 1", result.PassCount)
	}
}

// TestRunner_OrdersStructuralThenNoStubThenBehavioral pins the documented stage
// ordering so a future edit cannot silently reorder or drop a class.
func TestRunner_OrdersStructuralThenNoStubThenBehavioral(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := NewRunner(10 * time.Second)
	parsed := &ParsedAC{
		Structural: []StructuralCheck{{Type: "file_exists", Target: "a.go"}},
		NoStub:     []NoStubCheck{{Description: "ns", File: "a.go"}},
		Behavioral: []BehavioralCheck{{Command: "echo ok", ExpectedExitCode: 0, Description: "b"}},
	}
	result, err := r.RunAll(context.Background(), parsed, dir)
	if err != nil {
		t.Fatalf("RunAll: %v", err)
	}
	if result.TotalCount != 3 {
		t.Fatalf("TotalCount = %d, want 3", result.TotalCount)
	}
	wantOrder := []string{"structural", "no-stub", "behavioral"}
	for i, want := range wantOrder {
		if result.Checks[i].CheckType != want {
			t.Errorf("Checks[%d].CheckType = %q, want %q", i, result.Checks[i].CheckType, want)
		}
	}
}

// TestRunner_GrepMatchIsAdvisory verifies grep_match checks are reported as
// advisory (not counted as a pass), since the runner has no source files to
// evaluate the pattern against. Counting them as passes inflated the pass total
// and implied the pattern was found (CL5 R4 item 3).
func TestRunner_GrepMatchIsAdvisory(t *testing.T) {
	r := NewRunner(10 * time.Second)
	parsed := &ParsedAC{
		Structural: []StructuralCheck{
			{Type: "grep_match", Pattern: "func Foo"},
		},
	}

	result, err := r.RunAll(context.Background(), parsed, t.TempDir())
	if err != nil {
		t.Fatalf("RunAll: %v", err)
	}
	if len(result.Checks) != 1 {
		t.Fatalf("Checks length = %d, want 1", len(result.Checks))
	}
	if !result.Checks[0].Advisory {
		t.Error("grep_match check should be marked Advisory")
	}
	if result.PassCount != 0 {
		t.Errorf("PassCount = %d, want 0 (advisory must not count as a pass)", result.PassCount)
	}
	if result.FailCount != 0 {
		t.Errorf("FailCount = %d, want 0", result.FailCount)
	}
	if result.AdvisoryCount != 1 {
		t.Errorf("AdvisoryCount = %d, want 1", result.AdvisoryCount)
	}
	if result.TotalCount != 1 {
		t.Errorf("TotalCount = %d, want 1", result.TotalCount)
	}
}

// TestRunner_UnknownStructuralTypeIsAdvisory verifies an unrecognized structural
// check type is advisory rather than a silent pass (CL5 R4 item 3).
func TestRunner_UnknownStructuralTypeIsAdvisory(t *testing.T) {
	r := NewRunner(10 * time.Second)
	parsed := &ParsedAC{
		Structural: []StructuralCheck{
			{Type: "totally_unknown_check", Pattern: "x"},
		},
	}

	result, err := r.RunAll(context.Background(), parsed, t.TempDir())
	if err != nil {
		t.Fatalf("RunAll: %v", err)
	}
	if !result.Checks[0].Advisory {
		t.Error("unknown structural check type should be marked Advisory")
	}
	if result.PassCount != 0 || result.AdvisoryCount != 1 {
		t.Errorf("PassCount=%d AdvisoryCount=%d, want 0 and 1", result.PassCount, result.AdvisoryCount)
	}
}

// TestRunner_AdvisoryDoesNotFailVerdict verifies a mix of a real pass plus an
// advisory check keeps the pass total honest (advisory excluded) while the
// verdict stays PASSED (advisory is not a failure).
func TestRunner_AdvisoryDoesNotInflatePassCount(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "real.go"), []byte("package main"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := NewRunner(10 * time.Second)
	parsed := &ParsedAC{
		Structural: []StructuralCheck{
			{Type: "file_exists", Target: "real.go"},
			{Type: "grep_match", Pattern: "anything"},
		},
	}
	result, err := r.RunAll(context.Background(), parsed, dir)
	if err != nil {
		t.Fatalf("RunAll: %v", err)
	}
	if result.PassCount != 1 {
		t.Errorf("PassCount = %d, want 1 (only the real file_exists pass)", result.PassCount)
	}
	if result.AdvisoryCount != 1 {
		t.Errorf("AdvisoryCount = %d, want 1", result.AdvisoryCount)
	}
	if got := ComputeVerdict(result); got != VerdictPassed {
		t.Errorf("verdict = %s, want PASSED (advisory is not a failure)", got)
	}
}
