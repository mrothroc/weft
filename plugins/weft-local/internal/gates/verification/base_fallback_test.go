package verification

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildTestGateMissingBaseRunsTests(t *testing.T) {
	t.Setenv("GOWORK", "off")
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module example.invalid/base-fallback\n\ngo 1.24.0\n")
	writeFile(t, filepath.Join(root, "code.go"), "package fallback\n")
	writeFile(t, filepath.Join(root, "code_test.go"), "package fallback\nimport \"testing\"\nfunc TestMissingBase(t *testing.T) { t.Fatal(\"missing-base-test-marker\") }\n")
	runGit(t, root, "init")
	runGit(t, root, "add", ".")
	runGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=", "commit", "-qm", "fixture base")
	findings, err := (&BuildTestGate{}).Check(context.Background(), VerificationInput{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 1 || !strings.Contains(findings[0].Message, "go test -timeout=19m0s -count=1 -v ./...") || !strings.Contains(findings[0].Message, "missing-base-test-marker") {
		t.Fatalf("missing base skipped failing full-suite tests: findings=%+v", findings)
	}
}
