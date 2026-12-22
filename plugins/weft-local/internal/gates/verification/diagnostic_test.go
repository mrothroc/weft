package verification

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"wefthq.dev/weft/core/execproc"
)

func TestVerificationRejectionPaths(t *testing.T) {
	const pkg = "example.invalid/selection/changed"
	for _, tc := range []struct{ name, want string }{
		{"failed test", "test failed in " + pkg + " TestSelection"},
		{"setup failure", "setup failed in " + pkg},
		{"build failure", "build failed"},
		{"timeout", "verification timed out"},
		{"module_outside_workspace", "module_outside_workspace"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOWORK", "off")
			t.Setenv("GOPROXY", "off")
			t.Setenv("FIXTURE_SECRET", "private-canary")
			root, base := selectionRepo(t)
			g := BuildTestGate{}
			switch tc.name {
			case "failed test":
				writeFile(t, filepath.Join(root, "changed", "code_test.go"), `package changed
import ("os"; "testing")
func TestSelection(t *testing.T) {
 t.Run("secret_"+os.Getenv("FIXTURE_SECRET"),func(t *testing.T){t.Fatal(os.Getenv("FIXTURE_SECRET"))})
}
`)
			case "setup failure":
				writeFile(t, filepath.Join(root, "changed", "code_test.go"), "package changed\nimport _ \""+pkg+"\"\n")
			case "build failure":
				writeFile(t, filepath.Join(root, "changed", "code.go"), "package changed\nvar _ = privateCanary\n")
			case "timeout":
				writeFile(t, filepath.Join(root, "changed", "code.go"), "package changed\n// changed\n")
				g.testRunner = func(context.Context, execproc.Spec) execproc.Result {
					return execproc.Result{Class: execproc.Timeout, Err: context.DeadlineExceeded}
				}
			case "module_outside_workspace":
				writeFile(t, filepath.Join(root, "tool", "go.mod"), "module example.invalid/tool\n")
				writeFile(t, filepath.Join(root, "tool", "tool.go"), "package tool\n")
			}
			e, err := g.Evaluate(t.Context(), VerificationInput{Root: root, BaseCommit: base})
			if err != nil || e.CheckSucceeded || len(e.Evidence) != 0 || len(e.Findings) == 0 || (!e.Blocked && !isCorrectnessFailure(e.Findings[0])) {
				t.Fatalf("expected rejection, got %+v %v", e, err)
			}
			if tc.name == "failed test" && !strings.Contains(e.Findings[0].Message, "private-canary") {
				t.Fatal("fixture never emitted secret")
			}
			if got := e.RejectionDiagnostic(); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestReportDiagnosticDisclosure(t *testing.T) {
	root, _ := selectionRepo(t)
	const pkg = "example.invalid/selection/changed"
	t.Setenv("PRIVATE", "TestExisting")
	writeFile(t, filepath.Join(root, "changed", "extra_test.go"), "package changed\nfunc TestExisting(){}\nfunc TestImported(){}\n")
	labels := []failureLabel{
		{pkg, "test failed", "TestExisting"}, {pkg, "test failed", "TestImported"}, {pkg, "test failed", "TestForged"},
		{pkg, "test failed", "TestSelection"}, {"./other", "setup failed", ""}, {"./changed", "setup failed", ""},
		{"../../secret", "setup failed", ""}, {"example.invalid/selection/ghp_secret", "setup failed", ""},
	}
	got := reportDiagnostic(t.Context(), root, []string{"./changed"}, []string{"TOKEN=Imported"}, labels)
	for _, deny := range []string{"Existing", "Imported", "Forged", "secret", "other"} {
		if strings.Contains(got, deny) {
			t.Errorf("leaked %s in %q", deny, got)
		}
	}
	if !strings.Contains(got, "setup failed in ./changed") || !strings.Contains(got, pkg+" TestSelection") {
		t.Fatal(got)
	}
}

func TestReportDiagnosticLimit(t *testing.T) {
	root, _ := selectionRepo(t)
	var labels []failureLabel
	var files strings.Builder
	files.WriteString("package changed\n")
	for i := range 30 {
		name := fmt.Sprintf("TestLongFailure一%d", i)
		fmt.Fprintf(&files, "func %s(){}\n", name)
		labels = append(labels, failureLabel{"example.invalid/selection/changed", "test failed", name})
	}
	writeFile(t, filepath.Join(root, "changed", "many_test.go"), files.String())
	got := reportDiagnostic(t.Context(), root, []string{"./..."}, nil, labels)
	if len(got) > 512 || !utf8.ValidString(got) || !strings.HasSuffix(got, "... (truncated)") {
		t.Fatal(got)
	}
	for _, size := range []int{512, 513} {
		text := boundedText(strings.Repeat("a", size), 512)
		if len(text) != 512 || strings.HasSuffix(text, "... (truncated)") != (size > 512) {
			t.Fatalf("size=%d, got %q", size, text)
		}
	}
}
