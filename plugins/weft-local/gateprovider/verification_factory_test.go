package gateprovider

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/testutil/gitfixture"
	verifygate "wefthq.dev/weft/plugins/weft-local/gates/verification"
)

func TestVerificationFactoryDegradedPass(t *testing.T) {
	t.Setenv("GOWORK", "off")
	root := t.TempDir()
	gitfixture.Init(t, root, gitfixture.InitOptions{Files: map[string]string{
		"go.mod":  "module example.invalid/shared\n\ngo 1.24.0\n",
		"code.go": "package shared\n",
		"code_test.go": `package shared
import "testing"
func TestShared(t *testing.T){t.Fatal("base failure")}
`,
	}})
	base := gitfixture.Run(t, root, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(root, "code.go"), []byte("package shared\nconst Changed = true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	input := verifygate.VerificationInput{Root: root, BaseCommit: base}
	factory := verificationGateFactory()().(*verificationJSONGate)
	result, err := factory.Check(t.Context(), gate.StageOutput{Data: input})
	if err != nil || !result.Passed || !result.EvaluationSkipped || !strings.Contains(result.Reason, "degraded") || !strings.Contains(result.Reason, "TestShared") {
		t.Fatalf("unexpected result %+v, %v", result, err)
	}
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	neutral, err := factory.EvaluateJSON(t.Context(), raw)
	if err != nil || !neutral.Passed || !neutral.EvaluationSkipped || neutral.Reason != result.Reason {
		t.Fatalf("unexpected JSON result %+v, %v", neutral, err)
	}
}
