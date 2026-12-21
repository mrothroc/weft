//go:build unix

package processtest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestAdhocBindingRecoveryStartupUsesSelectedSource(t *testing.T) {
	f := newEnrollmentFixture(t)
	f.seed(t)
	child := enrollmentChild(t, "enroll-cli", "adhoc", "recover-binding", uuid.NewString(),
		"--root", f.root, "--expected-record", strings.Repeat("a", 64), "--reason", "operator recovery", "--json")
	dir := filepath.Join(child.Dir, ".weft")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := child.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "binding not found in this source scope") {
		t.Fatalf("recovery did not reach the selected authority: %v\n%s", err, out)
	}
	t.Log("recovery reached the selected authority without booting the cwd App")
}

func TestAdhocBindingRecoveryHelp(t *testing.T) {
	out, err := enrollmentChild(t, "enroll-cli", "adhoc", "recover-binding", "--help").CombinedOutput()
	for _, want := range []string{"--expected-record", "--accept-unproven-drain", "--expected-revision", "--reason", "--allow-unknown", "--json"} {
		if err != nil || !strings.Contains(string(out), want) {
			t.Fatalf("recovery help missing %s: %v\n%s", want, err, out)
		}
	}
	t.Log("recovery help describes the fenced and audited invocation")
}
