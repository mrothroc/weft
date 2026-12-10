package code

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gate "wefthq.dev/weft/plugins/weft-local/internal/review"
)

func TestStaticGate_ImplementsGateInterface(t *testing.T) {
	// Compile-time verification that StaticGate satisfies Gate[CodeInput].
	var _ Gate[CodeInput] = (*StaticGate)(nil)
}

func TestStaticGate_Name(t *testing.T) {
	g := NewStaticGate()
	if got := g.Name(); got != "code-static" {
		t.Errorf("Name() = %q, want %q", got, "code-static")
	}
}

func TestStaticGate_Security_HardcodedAWSKey(t *testing.T) {
	g := NewStaticGate()
	input := CodeInput{
		Files: []CodeFile{
			{
				Path:    "config.go",
				Content: `var key = "AKIAIOSFODNN7EXAMPLE"`,
			},
			// Provide a companion test file so Testing check doesn't fire.
			{Path: "config_test.go", Content: "package main"},
		},
	}

	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	securityFindings := filterFindings(findings, "CRITICAL", "Security")
	if len(securityFindings) != 1 {
		t.Errorf("expected 1 CRITICAL Security finding, got %d; findings: %v", len(securityFindings), findings)
	}
}

func TestStaticGate_Security_DetectsAWSKeyPastDefaultScannerLimit(t *testing.T) {
	content := strings.Repeat("x", 70*1024) + `var key = "AKIAIOSFODNN7EXAMPLE"`

	findings := checkLineFindings(CodeFile{
		Path:    "long_config.txt",
		Content: content,
	}, securityLineCheck)

	securityFindings := filterFindings(findings, "CRITICAL", "Security")
	if len(securityFindings) != 1 {
		t.Fatalf("expected 1 CRITICAL Security finding for long-line AWS key, got %d; findings: %v", len(securityFindings), findings)
	}
}

func TestStaticGate_ScannerErr_EmitsCriticalFindings(t *testing.T) {
	file := CodeFile{
		Path:    "oversized.txt",
		Content: strings.Repeat("x", scannerMaxBufferSize+1),
	}

	g := NewStaticGate()
	findings, err := g.Check(context.Background(), CodeInput{Files: []CodeFile{file}})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	securityFindings := filterFindings(findings, "CRITICAL", "Security")
	if len(securityFindings) != 1 {
		t.Fatalf("expected 1 CRITICAL Security scan-failure finding, got %d; findings: %v", len(securityFindings), securityFindings)
	}
	if !strings.Contains(securityFindings[0].Message, "scan failed:") {
		t.Fatalf("expected Security finding to report scan failure, got %q", securityFindings[0].Message)
	}

	qualityFindings := filterFindings(findings, "CRITICAL", "Code Quality")
	if len(qualityFindings) != 1 {
		t.Fatalf("expected 1 CRITICAL Code Quality scan-failure finding, got %d; findings: %v", len(qualityFindings), findings)
	}
	if !strings.Contains(qualityFindings[0].Message, "scan failed:") {
		t.Fatalf("expected Code Quality finding to report scan failure, got %q", qualityFindings[0].Message)
	}
}

func TestStaticGate_CodeReviewParityFixture_AWSKey(t *testing.T) {
	fixturePath := filepath.Join("testdata", "staticgate", "aws_secret.go.txt")
	content, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}

	g := NewStaticGate()
	findings, err := g.Check(context.Background(), CodeInput{
		Files: []CodeFile{{
			Path:    fixturePath,
			Content: string(content),
		}},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	securityFindings := filterFindingsAtLeast(findings, "HIGH", "Security")
	if len(securityFindings) == 0 {
		t.Fatalf("expected Security finding with severity >= HIGH for AWS-key fixture; findings: %v", findings)
	}
}

func TestStaticGate_Security_TightenedSecretPatterns(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    bool
	}{
		{
			name:    "password literal",
			content: `password = "hardcoded123"`,
			want:    true,
		},
		{
			name:    "password colon literal",
			content: `password: "hardcoded123"`,
			want:    true,
		},
		{
			name:    "go short secret literal",
			content: `secret := "hardcoded123"`,
			want:    true,
		},
		{
			name:    "aws key",
			content: `var key = "AKIAIOSFODNN7EXAMPLE"`,
			want:    true,
		},
		{
			name:    "password reset token from call",
			content: `password_reset_token = user.GetToken()`,
			want:    false,
		},
		{
			name:    "secret variable assignment",
			content: `secret := someVar`,
			want:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			findings := checkLineFindings(CodeFile{
				Path:    "config.go",
				Content: tt.content,
			}, securityLineCheck)
			got := len(filterFindings(findings, "CRITICAL", "Security")) > 0
			if got != tt.want {
				t.Fatalf("security finding = %t, want %t; findings: %v", got, tt.want, findings)
			}
		})
	}
}

func TestStaticGate_Security_ValueRules(t *testing.T) {
	tests := []struct{ name, content, severity string }{
		{"terraform name", `secret  = "database-url"`, "INFO"},
		{"manager name", `OWNER_SECRET = "owner-key"`, "INFO"},
		{"boolean", `X_REQUIRE_AUTH_TOKEN = "true"`, "INFO"},
		{"python flag fragment", `"--secret=" + os.environ[env + "_SECRET"]`, ""},
		// The --secret="$name" arm is nested inside the outer shell double quote,
		// so it is consumed as quoted key text and never reaches the CLI assignment
		// path: strict environment shape leaves this line at "" (unchanged).
		{"gcloud lookup", `[ "$(gcloud secrets versions access latest --secret="$name" | wc -c)" -gt 0 ]`, ""},
		{"cloud build reference", `--secret="$$scratch"`, ""},
		{"aws secret key", `aws_secret_access_key = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"`, "CRITICAL"},
		{"opaque token", `token = "abc123def456ghi789"`, "CRITICAL"},
		{"root discriminator", `const password = "hunter2supersecret"`, "CRITICAL"},
		{"password name", `password = "private-value"`, "INFO"},
		{"camelCase api key", `apiKey = "abc123def456ghi789"`, "CRITICAL"},
		{"camelCase token", `authToken = "abc123def456ghi789"`, "CRITICAL"},
		{"camelCase secret", `clientSecret = "abc123def456ghi789"`, "CRITICAL"},
		{"camelCase password", `dbPassword = "abc123def456ghi789"`, "CRITICAL"},
		{"camelCase user password", `userPassword = "abc123def456ghi789"`, "CRITICAL"},
		{"dollar mixed-case password", `password = "$SecretPass1234"`, "CRITICAL"},
		{"dollar lowercase password", `password = "$hunter2abc9xyz"`, "CRITICAL"},
		{"short password literal", `password = "Admin2024!"`, "CRITICAL"},
		{"bcrypt password", `password = "$2y$10$N9qo8uLOickgx2ZMRZoMyeIjZAgcfl7p92ldGxad68LJZdL17lhWy"`, "CRITICAL"},
		{"split literal around reference", `token = "Abc1${X}23Def456"`, "CRITICAL"},
		// Three chained references with four 3-byte literal spans ("Ab3",
		// "xY7", "Qm9", "Zk2"); joined they are "Ab3xY7Qm9Zk2": 12 bytes,
		// three classes and entropy log2(12) ~= 3.585, so CRITICAL.
		{"chained references qualify joined", "token = \"Ab3${A}xY7$(id)Qm9`date`Zk2$HOME_DIR\"", "CRITICAL"},
		// Joined spans "abcdefghijklmnopqrstuvwx" are 24 bytes but one class
		// (lowercase), so no CRITICAL; references present, so no finding.
		{"chained references do not qualify joined", "token = \"abcdef${A}ghijkl$(id)mnopqr`date`stuvwx$HOME_DIR\"", ""},
		{"password env reference", `password = "$DB_PASSWORD"`, ""},
		{"password command reference", `password = "$(vault read -field=pw secret/db)"`, ""},
		{"password short info", `password = "changeme"`, "INFO"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file := CodeFile{Path: "saved-plan.txt", Content: tt.content}
			for _, complete := range []bool{false, true} {
				var findings []gate.Finding
				if complete {
					evaluation, err := NewStaticGate().EvaluateComplete(context.Background(), CodeInput{Files: []CodeFile{file}})
					if err != nil {
						t.Fatal(err)
					}
					if err := evaluation.Validate(1); err != nil {
						t.Fatal(err)
					}
					findings = evaluation.Findings
				} else {
					var err error
					findings, err = NewStaticGate().Check(context.Background(), CodeInput{Files: []CodeFile{file}})
					if err != nil {
						t.Fatal(err)
					}
				}
				var severity string
				for _, f := range findings {
					if f.Category == "Security" {
						if severity != "" {
							t.Fatalf("multiple security findings: %+v", findings)
						}
						severity = f.Severity
					}
				}
				if severity != tt.severity {
					t.Errorf("complete=%t: Security severity = %q, want %q", complete, severity, tt.severity)
				}
			}
		})
	}
}

func TestStaticGate_Security_SkipsTestFiles(t *testing.T) {
	g := NewStaticGate()
	input := CodeInput{
		Files: []CodeFile{
			{
				Path:    "config.go",
				Content: `var token = "abc123def456ghi789"`,
			},
			{
				Path:    "config_test.go",
				Content: `var token = "abc123def456ghi789"`,
			},
		},
	}

	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	securityFindings := filterFindings(findings, "CRITICAL", "Security")
	if len(securityFindings) != 1 {
		t.Fatalf("expected 1 CRITICAL Security finding, got %d; findings: %v", len(securityFindings), findings)
	}
	if !strings.Contains(securityFindings[0].Message, "config.go") {
		t.Errorf("expected finding message to contain config.go, got %q", securityFindings[0].Message)
	}
	if strings.Contains(securityFindings[0].Message, "config_test.go") {
		t.Errorf("expected finding message not to contain config_test.go, got %q", securityFindings[0].Message)
	}
}

func TestStaticGate_CodeQuality_TODO(t *testing.T) {
	g := NewStaticGate()
	input := CodeInput{
		Files: []CodeFile{
			{
				Path:    "handler.go",
				Content: "// TODO: implement this\nfunc Handle() {}",
			},
			{Path: "handler_test.go", Content: "package main"},
		},
	}

	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	qualityFindings := filterFindings(findings, "MEDIUM", "Code Quality")
	if len(qualityFindings) != 1 {
		t.Errorf("expected 1 MEDIUM Code Quality finding for TODO, got %d; findings: %v", len(qualityFindings), findings)
	}
}

func TestStaticGate_CodeQuality_FIXME(t *testing.T) {
	g := NewStaticGate()
	input := CodeInput{
		Files: []CodeFile{
			{
				Path:    "handler.go",
				Content: "// FIXME: broken\nfunc Handle() {}",
			},
			{Path: "handler_test.go", Content: "package main"},
		},
	}

	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	qualityFindings := filterFindings(findings, "MEDIUM", "Code Quality")
	if len(qualityFindings) != 1 {
		t.Errorf("expected 1 MEDIUM Code Quality finding for FIXME, got %d; findings: %v", len(qualityFindings), findings)
	}
}

func TestStaticGate_FileIntegrity_EmptyPath(t *testing.T) {
	g := NewStaticGate()
	input := CodeInput{
		Files: []CodeFile{
			{
				Path:    "",
				Content: "package main\nfunc main() {}",
			},
		},
	}

	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	integrityFindings := filterFindings(findings, "CRITICAL", "File Integrity")
	if len(integrityFindings) != 1 {
		t.Errorf("expected 1 CRITICAL File Integrity finding for empty path, got %d; findings: %v", len(integrityFindings), findings)
	}
}

func TestStaticGate_Testing_MissingCompanionTest(t *testing.T) {
	g := NewStaticGate()
	input := CodeInput{
		Files: []CodeFile{
			{
				Path:    "handlers.go",
				Content: "package main\nfunc Handle() {}",
			},
			// No handlers_test.go companion provided.
		},
	}

	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	testFindings := filterFindings(findings, "MEDIUM", "Testing")
	if len(testFindings) != 1 {
		t.Errorf("expected 1 MEDIUM Testing finding for missing companion, got %d; findings: %v", len(testFindings), findings)
	}
}

func TestStaticGate_Testing_CompanionTestOnDiskSuppressesFinding(t *testing.T) {
	dir := t.TempDir()
	sourcePath := filepath.Join(dir, "foo.go")
	testPath := filepath.Join(dir, "foo_test.go")

	if err := os.WriteFile(sourcePath, []byte("package main\n\nfunc Foo() {}\n"), 0o600); err != nil {
		t.Fatalf("write source file: %v", err)
	}
	if err := os.WriteFile(testPath, []byte("package main\n\nfunc TestFoo(t *testing.T) {}\n"), 0o600); err != nil {
		t.Fatalf("write test file: %v", err)
	}

	g := NewStaticGate()
	findings, err := g.Check(context.Background(), CodeInput{
		Files: []CodeFile{
			{
				Path:    sourcePath,
				Content: "package main\n\nfunc Foo() {}\n",
			},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	testFindings := filterFindings(findings, "MEDIUM", "Testing")
	if len(testFindings) != 0 {
		t.Fatalf("expected no MEDIUM Testing findings when companion exists on disk, got %d; findings: %v", len(testFindings), findings)
	}
}

func TestStaticGate_Testing_NoCompanionOnDiskEmitsFinding(t *testing.T) {
	dir := t.TempDir()
	sourcePath := filepath.Join(dir, "bar.go")

	if err := os.WriteFile(sourcePath, []byte("package main\n\nfunc Bar() {}\n"), 0o600); err != nil {
		t.Fatalf("write source file: %v", err)
	}

	g := NewStaticGate()
	findings, err := g.Check(context.Background(), CodeInput{
		Files: []CodeFile{
			{
				Path:    sourcePath,
				Content: "package main\n\nfunc Bar() {}\n",
			},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	testFindings := filterFindings(findings, "MEDIUM", "Testing")
	if len(testFindings) != 1 {
		t.Fatalf("expected 1 MEDIUM Testing finding when no companion exists on disk, got %d; findings: %v", len(testFindings), findings)
	}
}

// TestStaticGate_Testing_RelativePathDoesNotStatCwd locks in the hermetic
// behavior of the filesystem fallback: for a RELATIVE file.Path, the fallback is
// skipped entirely, so an unrelated <name>_test.go sitting in the process cwd
// must NOT spuriously suppress the missing-companion finding. The gate runs from
// a temp cwd that contains a matching foo_test.go, yet the relative "foo.go"
// input (with no companion in the submitted set) must still emit the finding.
func TestStaticGate_Testing_RelativePathDoesNotStatCwd(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "foo_test.go"), []byte("package main\n\nfunc TestFoo(t *testing.T) {}\n"), 0o600); err != nil {
		t.Fatalf("write decoy test file: %v", err)
	}

	origWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("chdir: %v", err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(origWD); err != nil {
			t.Fatalf("restore cwd: %v", err)
		}
	})

	g := NewStaticGate()
	findings, err := g.Check(context.Background(), CodeInput{
		Files: []CodeFile{
			{
				Path:    "foo.go", // relative — fallback must not stat against cwd
				Content: "package main\n\nfunc Foo() {}\n",
			},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	testFindings := filterFindings(findings, "MEDIUM", "Testing")
	if len(testFindings) != 1 {
		t.Fatalf("expected 1 MEDIUM Testing finding for relative path despite a cwd decoy test, got %d; findings: %v", len(testFindings), findings)
	}
}

func TestStaticGate_BestPractices_LongFunction(t *testing.T) {
	g := NewStaticGate()

	// Build a function that spans 120 lines (func line + 118 body lines + closing brace).
	var sb strings.Builder
	sb.WriteString("package main\n\n")
	sb.WriteString("func veryLongFunction() {\n")
	for i := 0; i < 118; i++ {
		fmt.Fprintf(&sb, "\t_ = %d\n", i)
	}
	sb.WriteString("}\n")

	input := CodeInput{
		Files: []CodeFile{
			{
				Path:    "long.go",
				Content: sb.String(),
			},
			{Path: "long_test.go", Content: "package main"},
		},
	}

	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	bpFindings := filterFindings(findings, "LOW", "Best Practices")
	if len(bpFindings) != 1 {
		t.Errorf("expected 1 LOW Best Practices finding for long function, got %d; findings: %v", len(bpFindings), findings)
	}
}

func TestStaticGate_BestPractices_ParseErrorEmitsInfo(t *testing.T) {
	g := NewStaticGate()
	input := CodeInput{
		Files: []CodeFile{
			{
				Path: "broken.go",
				Content: `package main

func broken() {
`,
			},
			{Path: "broken_test.go", Content: "package main"},
		},
	}

	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	bpFindings := filterFindings(findings, "INFO", "Best Practices")
	if len(bpFindings) != 1 {
		t.Fatalf("expected 1 INFO Best Practices parse-error finding, got %d; findings: %v", len(bpFindings), findings)
	}
	if !strings.Contains(bpFindings[0].Message, "skipped: parse error on broken.go:") {
		t.Fatalf("expected parse-error message to include file, got %q", bpFindings[0].Message)
	}
}

func TestStaticGate_CleanFile_ZeroFindings(t *testing.T) {
	g := NewStaticGate()

	input := CodeInput{
		Files: []CodeFile{
			{
				Path:    "static.go",
				Content: "package code\n\nfunc hello() {\n\treturn\n}\n",
			},
			{Path: "static_test.go", Content: "package code"},
		},
	}

	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(findings) != 0 {
		t.Errorf("expected zero findings for clean in-memory file, got %d: %v", len(findings), findings)
	}
}

func TestStaticGate_CleanInMemoryTestFile_ZeroFindings(t *testing.T) {
	g := NewStaticGate()

	input := CodeInput{
		Files: []CodeFile{
			{
				Path:    "static_test.go",
				Content: "package code\n\nfunc TestExample(t *testing.T) {\n\tt.Log(\"ok\")\n}\n",
			},
		},
	}

	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(findings) != 0 {
		t.Errorf("expected zero findings for clean in-memory test file, got %d: %v", len(findings), findings)
	}
}

func TestStaticGate_AllIssues_MultipleFindingsAndLowScore(t *testing.T) {
	g := NewStaticGate()

	// Build content with all issues:
	// 1. empty path -> File Integrity CRITICAL
	// 2. hardcoded secret -> Security CRITICAL
	// 3. TODO comment -> Code Quality MEDIUM
	// 4. no companion test -> Testing MEDIUM
	// 5. function >100 lines -> Best Practices LOW
	var sb strings.Builder
	sb.WriteString("package main\n\n")
	sb.WriteString(`var apiKey = "AKIAIOSFODNN7EXAMPLE"` + "\n")
	sb.WriteString("// TODO: fix this later\n\n")
	sb.WriteString("func massiveFunction() {\n")
	for i := 0; i < 118; i++ {
		fmt.Fprintf(&sb, "\t_ = %d\n", i)
	}
	sb.WriteString("}\n")

	input := CodeInput{
		Files: []CodeFile{
			{
				Path:    "nonexistent_all_issues.go",
				Content: sb.String(),
			},
			{
				Path:    "",
				Content: "package main\n",
			},
			// No companion test file provided.
		},
	}

	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(findings) != 5 {
		t.Errorf("expected 5 findings (one per check), got %d:", len(findings))
		for i, f := range findings {
			t.Errorf("  [%d] %s/%s: %s", i, f.Severity, f.Category, f.Message)
		}
	}

	// Verify score with CodeDimensions is < 70 (NEEDS_REVISION).
	score := Score(findings, CodeDimensions)
	if score >= DefaultThreshold {
		t.Errorf("expected score < %.1f for file with all issues, got %.1f", DefaultThreshold, score)
	}

	disposition := DeriveDisposition(score, DefaultThreshold)
	if disposition != DispositionNeedsRevision {
		t.Errorf("expected NEEDS_REVISION disposition, got %q (score=%.1f)", disposition, score)
	}
}

func TestStaticGate_SingleTODO_ApprovedWithFindings(t *testing.T) {
	g := NewStaticGate()

	// A file with only a single TODO - should still score > 70 and be APPROVED.
	input := CodeInput{
		Files: []CodeFile{
			{
				Path:    "static.go", // may not exist on disk, that's OK - we check score not integrity
				Content: "package code\n\n// TODO: clean up naming\nfunc Do() {}\n",
			},
			{Path: "static_test.go", Content: "package code"},
		},
	}

	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Filter to only the TODO finding (ignore File Integrity if path doesn't exist).
	todoFindings := filterFindings(findings, "MEDIUM", "Code Quality")
	if len(todoFindings) != 1 {
		t.Errorf("expected exactly 1 MEDIUM Code Quality finding, got %d", len(todoFindings))
	}

	// Score with only a single MEDIUM Code Quality finding should be > 70.
	// Code Quality weight = 0.25, MEDIUM cost = 0.50
	// Code Quality: 0.25 * (1 - 0.50) = 0.125
	// All others full: 0.25 + 0.20 + 0.20 + 0.10 = 0.75
	// Total = (0.125 + 0.75) * 100 = 87.5
	score := Score(todoFindings, CodeDimensions)
	if score <= DefaultThreshold {
		t.Errorf("expected score > %.1f for single TODO finding, got %.1f", DefaultThreshold, score)
	}

	disposition := DeriveDisposition(score, DefaultThreshold)
	if disposition != DispositionApproved {
		t.Errorf("expected APPROVED disposition for single TODO, got %q (score=%.1f)", disposition, score)
	}
}

func TestCodeDimensions_Weights(t *testing.T) {
	if len(CodeDimensions) == 0 {
		t.Fatal("CodeDimensions should not be empty")
	}

	var total float64
	for _, d := range CodeDimensions {
		total += d.Weight
	}
	// Allow small floating-point tolerance.
	if total < 0.99 || total > 1.01 {
		t.Errorf("CodeDimensions weights sum to %f, want ~1.0", total)
	}
}

func TestCodeDimensions_ExpectedNames(t *testing.T) {
	expected := map[string]float64{
		"Security":       0.25,
		"Code Quality":   0.25,
		"Testing":        0.20,
		"Best Practices": 0.20,
		"File Integrity": 0.10,
	}

	for _, dim := range CodeDimensions {
		wantWeight, ok := expected[dim.Name]
		if !ok {
			t.Errorf("unexpected dimension %q", dim.Name)
			continue
		}
		if dim.Weight != wantWeight {
			t.Errorf("dimension %q: weight = %f, want %f", dim.Name, dim.Weight, wantWeight)
		}
		delete(expected, dim.Name)
	}
	for name := range expected {
		t.Errorf("missing expected dimension %q", name)
	}
}

// ── GeneratedClientGate tests ────────────────────────────────────────────

func TestGeneratedClientGate_FlagsMissingGenDir(t *testing.T) {
	g := NewGeneratedClientGate()

	// BFF file without gen/ directory.
	input := CodeInput{
		Files: []CodeFile{{
			Path:    "internal/bff/executor.go",
			Content: "package bff\nimport \"net/http\"\nfunc do() { http.Get(\"x\") }",
		}},
	}

	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(findings) == 0 {
		t.Error("expected findings for missing gen/ directory")
	}
	if findings[0].Severity != "CRITICAL" {
		t.Errorf("expected CRITICAL, got %s", findings[0].Severity)
	}
}

func TestGeneratedClientGate_PassesNonBFFFiles(t *testing.T) {
	g := NewGeneratedClientGate()

	// Files not in a bff/ directory — gate should not fire.
	input := CodeInput{
		Files: []CodeFile{{
			Path:    "internal/service/task.go",
			Content: "package service\nimport \"net/http\"\n",
		}},
	}

	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(findings) != 0 {
		t.Errorf("expected no findings for non-BFF files, got %d", len(findings))
	}
}

func TestGeneratedClientGate_SkipsGenFiles(t *testing.T) {
	g := NewGeneratedClientGate()

	// Files in gen/ should be ignored (not flagged).
	input := CodeInput{
		Files: []CodeFile{{
			Path:    "internal/bff/gen/gen_client.go",
			Content: "package gen\nimport \"net/http\"\ntype Client struct{ c *http.Client }",
		}},
	}

	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(findings) != 0 {
		t.Errorf("expected no findings for gen/ files, got %d", len(findings))
	}
}

func TestGeneratedClientGate_DetectsGenFileFromInputFiles(t *testing.T) {
	g := NewGeneratedClientGate()

	input := CodeInput{
		Files: []CodeFile{
			{
				Path:    "internal/bff/executor.go",
				Content: "package bff\nimport \"net/http\"\nfunc do() { http.Get(\"x\") }",
			},
			{
				Path:    "internal/bff/gen/client.go",
				Content: "package gen\n\ntype Client struct{}",
			},
		},
	}

	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(filterFindings(findings, "CRITICAL", "Best Practices")) != 0 {
		t.Fatalf("expected in-memory gen file to satisfy generated-client presence check; findings: %v", findings)
	}
	if got := filterFindings(findings, "HIGH", "Best Practices"); len(got) != 1 {
		t.Fatalf("expected 1 HIGH finding for missing gen import, got %d; findings: %v", len(got), findings)
	}
}

func TestGeneratedClientGate_PassesWithInMemoryGenFileAndImport(t *testing.T) {
	g := NewGeneratedClientGate()

	input := CodeInput{
		Files: []CodeFile{
			{
				Path:    "internal/bff/executor.go",
				Content: "package bff\nimport \"github.com/example/project/internal/bff/gen\"\nfunc do(c *gen.Client) {}",
			},
			{
				Path:    "internal/bff/gen/client.go",
				Content: "package gen\n\ntype Client struct{}",
			},
		},
	}

	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(findings) != 0 {
		t.Fatalf("expected no findings for in-memory BFF file importing in-memory gen client, got %d: %v", len(findings), findings)
	}
}

func TestGeneratedClientGate_IgnoresGenPathInComment(t *testing.T) {
	g := NewGeneratedClientGate()
	input := CodeInput{
		Files: []CodeFile{
			{
				Path: "internal/bff/executor.go",
				Content: `package bff

// import "github.com/example/project/internal/bff/gen"
func do() {}
`,
			},
			{
				Path:    "internal/bff/gen/client.go",
				Content: "package gen\n\ntype Client struct{}",
			},
		},
	}

	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := filterFindings(findings, "HIGH", "Best Practices"); len(got) != 1 {
		t.Fatalf("expected 1 HIGH finding because comment is not an import, got %d; findings: %v", len(got), findings)
	}
}

func TestGeneratedClientGate_IgnoresGenPathInStringLiteral(t *testing.T) {
	g := NewGeneratedClientGate()
	input := CodeInput{
		Files: []CodeFile{
			{
				Path: "internal/bff/executor.go",
				Content: `package bff

const generatedPath = "github.com/example/project/internal/bff/gen"

func do() {}
`,
			},
			{
				Path:    "internal/bff/gen/client.go",
				Content: "package gen\n\ntype Client struct{}",
			},
		},
	}

	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := filterFindings(findings, "HIGH", "Best Practices"); len(got) != 1 {
		t.Fatalf("expected 1 HIGH finding because string literal is not an import, got %d; findings: %v", len(got), findings)
	}
}

// TestGeneratedClientGate_UnrelatedGenImportDoesNotSatisfy pins the
// false-positive fix: an import whose final
// segment is "gen" but which is NOT the reviewed BFF directory's own
// gen/ subpackage must NOT be accepted as "uses the generated client".
// The BFF dir's real gen client file IS present, so the gate gets past
// the CRITICAL missing-gen-dir check and must emit the HIGH "does not
// import the gen/ package" finding because the only /gen import is an
// unrelated codegen package.
func TestGeneratedClientGate_UnrelatedGenImportDoesNotSatisfy(t *testing.T) {
	g := NewGeneratedClientGate()
	input := CodeInput{
		Files: []CodeFile{
			{
				Path:    "internal/bff/executor.go",
				Content: "package bff\nimport \"github.com/example/project/internal/codegen/gen\"\nfunc do(c *gen.Thing) {}",
			},
			{
				// The BFF dir's own generated client IS present, so the
				// missing-gen-dir CRITICAL does not fire.
				Path:    "internal/bff/gen/client.go",
				Content: "package gen\n\ntype Client struct{}",
			},
		},
	}

	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := filterFindings(findings, "CRITICAL", "Best Practices"); len(got) != 0 {
		t.Fatalf("did not expect CRITICAL (gen dir present), got %d; findings: %v", len(got), findings)
	}
	if got := filterFindings(findings, "HIGH", "Best Practices"); len(got) != 1 {
		t.Fatalf("expected 1 HIGH finding: unrelated /gen import must not satisfy the BFF gen-client check; got %d; findings: %v", len(got), findings)
	}
}

// TestGeneratedClientGate_TopLevelBFFGenImport pins that a top-level
// "bff" directory's own gen subpackage import is still accepted after
// the tightening (bffDir="bff", target="bff/gen").
func TestGeneratedClientGate_TopLevelBFFGenImport(t *testing.T) {
	g := NewGeneratedClientGate()
	input := CodeInput{
		Files: []CodeFile{
			{
				Path:    "bff/executor.go",
				Content: "package bff\nimport \"github.com/example/project/bff/gen\"\nfunc do(c *gen.Client) {}",
			},
			{
				Path:    "bff/gen/client.go",
				Content: "package gen\n\ntype Client struct{}",
			},
		},
	}

	findings, err := g.Check(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(findings) != 0 {
		t.Fatalf("expected no findings for top-level bff importing bff/gen, got %d: %v", len(findings), findings)
	}
}

func TestExtractBFFDir(t *testing.T) {
	tests := []struct {
		path string
		want string
	}{
		{"internal/bff/executor.go", "internal/bff"},
		{"internal/bff/gen/gen_client.go", ""},
		{"internal/service/task.go", ""},
		{"internal/bff/executor_test.go", ""},
		{"internal\\bff\\executor.go", "internal/bff"},
		{"bff/executor.go", "bff"},
	}
	for _, tt := range tests {
		got := extractBFFDir(tt.path)
		if got != tt.want {
			t.Errorf("extractBFFDir(%q) = %q, want %q", tt.path, got, tt.want)
		}
	}
}

// --- Helpers ---

// filterFindings returns findings matching the given severity and category.
//
// Operates on []gate.Finding because an earlier refactor standardised the
// package-internal Finding type on internal/gate.Finding (the same type the
// public Check methods return). Field shape is identical to the original
// local Finding type used in core/gates/code/static_test.go pre-move.
func filterFindings(findings []gate.Finding, severity, category string) []gate.Finding {
	var result []gate.Finding
	for _, f := range findings {
		if f.Severity == severity && f.Category == category {
			result = append(result, f)
		}
	}
	return result
}

func filterFindingsAtLeast(findings []gate.Finding, minSeverity, category string) []gate.Finding {
	minRank := severityRank(minSeverity)
	var result []gate.Finding
	for _, f := range findings {
		if f.Category == category && severityRank(f.Severity) >= minRank {
			result = append(result, f)
		}
	}
	return result
}

func severityRank(severity string) int {
	switch strings.ToUpper(strings.TrimSpace(severity)) {
	case "CRITICAL":
		return 4
	case "HIGH":
		return 3
	case "MEDIUM":
		return 2
	case "LOW":
		return 1
	default:
		return 0
	}
}
