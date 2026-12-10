//go:build unix

package cli

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

func TestAdhocEnrollExistingExportControl(t *testing.T) {
	cliartifact.ParallelProcess(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
	wrapper := filepath.Join(t.TempDir(), "export-fixture")
	script := "#!/bin/sh\nexec " + quote(self) + " -test.run=^TestAdhocEnrollProcess$ -- enroll-cli \"$@\"\n"
	if err = os.WriteFile(wrapper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	inputs := fixtureEnvironment(captureFixtureInputs(), "GO_WEFT_ISSUER_TEST_BINARY", wrapper)
	for _, item := range []struct {
		name string
		run  func(*testing.T)
	}{{"parity", TestIssuerContextProcessParityAndPrivateDiagnostics}, {"refusals", TestIssuerContextProcessRefusals}, {"arguments", TestIssuerContextStaticAndArgumentRefusals}, {"human", TestIssuerContextHumanOutputPrivate}, {"alias", TestIssuerContextPhysicalAliasAndRestartStable}} {
		t.Run(item.name, func(t *testing.T) {
			name := runtime.FuncForPC(reflect.ValueOf(item.run).Pointer()).Name()
			name = name[strings.LastIndexByte(name, '.')+1:]
			child := exec.CommandContext(t.Context(), self, "-test.v", "-test.run=^"+name+"$")
			child.Env = inputs.Environ()
			child.Dir = t.TempDir()
			out, err := child.CombinedOutput()
			t.Logf("issuer control %s:\n%s", name, out)
			if err != nil || !bytes.Contains(out, []byte("--- PASS: "+name+" ")) {
				t.Fatalf("issuer control did not complete: %v\n%s", err, out)
			}
		})
	}
}
