//go:build unix

package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func testAdhocEnrollMaintenanceRuntimeFailure(t *testing.T) {
	f := newEnrollmentFixture(t)
	inputs := runtimepath.Capture()
	layout, err := inputs.Layout()
	if err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(layout.Root, "maintenance", "enrollment.lock")
	if err := os.MkdirAll(lock, 0700); err != nil {
		t.Fatal(err)
	}
	cmd := newAdhocErrorTestCommand(t, adhocEnrollCmd, nil)
	if err := cmd.Flags().Set("root", f.root); err != nil {
		t.Fatal(err)
	}
	err = runAdhocEnroll(cmd, nil, inputs)
	var pathErr *os.PathError
	var typed interface{ ErrorKind() string }
	if !errors.As(err, &pathErr) || pathErr.Path != "enrollment.lock" || errors.As(err, &typed) {
		t.Fatalf("fixture missed untyped maintenance lock open: %T: %v", err, err)
	}
	t.Logf("direct untyped maintenance error reached: %T: %v", pathErr, pathErr)
	out, diag, invokeErr := f.invoke(t)
	assertAdhocRuntimeFailure(t, out, diag, invokeErr, "adhoc_enrollment_unavailable", f.root, lock)
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	f.enroll(t) // A valid control after removing the injected filesystem fault.
}

var errAdhocIssuerOutput = errors.New("private-issuer-output-5671")

type adhocIssuerFailingWriter struct {
	calls   int
	reached string
}

func (w *adhocIssuerFailingWriter) Write([]byte) (int, error) {
	w.calls++
	var err error
	if w.reached != "" {
		err = os.WriteFile(w.reached, []byte("issuer output reached\n"), 0600)
	}
	return 0, errors.Join(errAdhocIssuerOutput, err)
}

func TestIssuerContextUntypedOutputFailure(t *testing.T) {
	f := newIssuerProcessFixture(t, "", true)
	writer := &adhocIssuerFailingWriter{}
	cmd := newAdhocErrorTestCommand(t, issuerContextCmd, func(*cobra.Command, []string) error { return nil })
	for key, value := range map[string]string{"root": f.root, "plugin": issuerFixtureID, "json": "true"} {
		if err := cmd.Flags().Set(key, value); err != nil {
			t.Fatal(err)
		}
	}
	cmd.SetOut(writer)
	err := runIssuerContext(cmd, nil, runtimepath.Capture())
	var typed interface{ ErrorKind() string }
	if writer.calls != 1 || !errors.Is(err, errAdhocIssuerOutput) || errors.As(err, &typed) {
		t.Fatalf("fixture missed untyped issuer output: calls=%d err=%T: %v", writer.calls, err, err)
	}
	reached := filepath.Join(t.TempDir(), "output-reached")
	child := enrollmentChild(t, "enroll-cli", "adhoc", "issuer-context", "--plugin", issuerFixtureID, "--root", f.root, "--json")
	child.Env = append(child.Env, "GO_WEFT_ISSUER_BROKEN_OUTPUT=1", "GO_WEFT_ISSUER_OUTPUT_REACHED="+reached)
	var out, diag bytes.Buffer
	child.Stdout, child.Stderr = &out, &diag
	invokeErr := child.Run()
	if marker, err := os.ReadFile(reached); err != nil || string(marker) != "issuer output reached\n" {
		t.Fatalf("child never reached failing output: marker=%q err=%v exit=%v stderr=%s", marker, err, invokeErr, &diag)
	}
	assertAdhocRuntimeFailure(t, out.Bytes(), diag.Bytes(), invokeErr, "adhoc_issuer_context_unavailable", f.root, reached, errAdhocIssuerOutput.Error())
}

func assertAdhocRuntimeFailure(t *testing.T, out, diagnostic []byte, err error, kind string, private ...string) {
	t.Helper()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || len(out) != 0 {
		t.Errorf("expected exit 1 with empty stdout: exit=%v stdout=%q stderr=%s", err, out, diagnostic)
	}
	var envelope struct {
		Error *transport.ProtocolError `json:"error"`
	}
	decoder := json.NewDecoder(bytes.NewReader(diagnostic))
	if err := decoder.Decode(&envelope); err != nil || envelope.Error == nil {
		t.Errorf("runtime failure is not a safe JSON error: err=%v stderr=%s", err, diagnostic)
		return
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		t.Errorf("runtime failure emitted more than one JSON object: %v: %s", err, diagnostic)
	}
	if envelope.Error.ErrorKind() != kind || envelope.Error.Code != "INTERNAL" {
		t.Errorf("runtime kind=%q code=%q; want %s / INTERNAL", envelope.Error.ErrorKind(), envelope.Error.Code, kind)
	}
	for _, marker := range private {
		if bytes.Contains(diagnostic, []byte(marker)) {
			t.Errorf("private runtime diagnostic escaped: %q", marker)
		}
	}
}
