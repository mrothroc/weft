package runtimegates

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/worker"
)

func acceptanceModule(t *testing.T) string {
	t.Helper()
	root := newGitRoot(t)
	for name, body := range map[string]string{
		"go.mod": "module example.org/check\n\ngo 1.24\n",
		"answer_test.go": `package check
import "testing"
func TestAnswer(t *testing.T){}
func TestSkipped(t *testing.T){t.Skip()}
`,
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestAcceptanceGoPackagesAndNamedTests(t *testing.T) {
	root := acceptanceModule(t)
	// Exercise a symlinked ancestor like macOS /var even with a physical TMPDIR.
	parent := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(filepath.Dir(root), parent); err != nil {
		t.Fatal(err)
	}
	root = filepath.Join(parent, filepath.Base(root))
	if err := os.Mkdir(filepath.Join(root, "other"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "other", "other.go"), []byte("package other\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runner := NewAcceptanceCheckGateRunner(root)
	for _, tc := range []struct {
		ac       string
		pass, na bool
		reason   string
	}{
		{"TestAnswer covers the behavior. go test ./... exits 0.", true, false, "TestAnswer"},
		{"go test -count=1 -run '^TestAnswer$' . -v passes", true, false, "TestAnswer"},
		{"TestAnswer", true, false, "TestAnswer"},
		{"go test . ./other/...", true, false, "2 package runs"},
		{"Update answer_test.go. TestAnswer must run.", true, false, "Named paths matched"},
		{"Update answer_test.go. TestAbsent must run.", false, false, "TestAbsent"},
		{"go test ./...; make verify-generated exits 0", true, false, "make verify-generated"},
		{"TestSkipped must run", false, false, "TestSkipped"},
		{"go test -run TestMissing ./...", false, false, "TestMissing"},
		{"TestAbsent covers behavior. go test ./...", false, false, "TestAbsent"},
		{"npm test", false, true, "npm test"},
		{"pytest -q", false, true, "pytest"},
		{"Criteria that name go test packages and test names.", false, true, "AC not evaluated."},
		{"make verify-generated", false, true, "make verify-generated"},
		{"go test -exec bad ./...", false, false, "unsupported"},
	} {
		t.Run(tc.ac, func(t *testing.T) {
			input := worker.WorkflowGateInput{Root: root, Acceptance: tc.ac}
			gr, err := runner.RunLocal(t.Context(), "acceptance_check", gate.StageOutput{Data: input})
			if err != nil || gr.Passed != tc.pass || gr.NotApplicable != tc.na || gr.IsEvaluatedPass() != tc.pass || !strings.Contains(gr.Reason, tc.reason) {
				t.Fatalf("got %+v, %v", gr, err)
			}
			neutral, handled, err := runner.AsLocalGateFunc()(t.Context(), "acceptance_check", input)
			if err != nil || !handled || neutral.Passed != tc.pass || neutral.NotApplicable != tc.na || neutral.Reason != gr.Reason {
				t.Fatalf("neutral %+v, %v", neutral, err)
			}
		})
	}
}

func TestAcceptanceMissingNamedTest(t *testing.T) {
	root := acceptanceModule(t)
	runner := NewAcceptanceCheckGateRunner(root)
	marker := filepath.Join(t.TempDir(), "ran")
	check := func(ac string, pass, ran bool) {
		t.Helper()
		input := worker.WorkflowGateInput{Root: root, Acceptance: ac}
		result, err := runner.RunLocal(t.Context(), "acceptance_check", gate.StageOutput{Data: input})
		if err != nil || result.NotApplicable || result.Passed != pass || !strings.Contains(result.Reason, "TestAnswer") {
			t.Fatalf("got %+v, %v", result, err)
		}
		if _, err := os.Stat(marker); (err == nil) != ran {
			t.Fatalf("expected execution=%t: %v", ran, err)
		}
	}
	for _, tc := range []struct {
		name, body string
		pass, ran  bool
	}{
		{"TestAnswerExtra", "", false, false},
		{"TestAnswer", "t.Fatal()", false, true},
		{"TestAnswer", "", true, true},
	} {
		src := fmt.Sprintf("package check\nimport (\"testing\";\"os\")\nfunc %s(t *testing.T){if err:=os.WriteFile(%q,nil,0600);err!=nil{t.Fatal(err)};%s}\n", tc.name, marker, tc.body)
		if err := os.WriteFile(filepath.Join(root, "answer_test.go"), []byte(src), 0600); err != nil {
			t.Fatal(err)
		}
		check("go test -run TestAnswer .", tc.pass, tc.ran)
		if tc.ran {
			if err := os.Remove(marker); err != nil {
				t.Fatal(err)
			}
		}
	}
	check("TestAnswer must pass. go test .", true, true)
}
