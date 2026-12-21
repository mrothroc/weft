//go:build darwin || linux

package clifixture

import (
	"context"
	"os"
	"testing"

	"wefthq.dev/weft/core/execproc"
)

// The shell fixture is joined by execproc. The test supplies the census input
// while keeping the production observer and its durable drain receipt.
type DirtyResultProbe struct{}

func (DirtyResultProbe) Capture(_ context.Context, pid int) (execproc.ProcessIdentity, error) {
	return execproc.ProcessIdentity{PID: pid, Group: pid, Birth: "fixture"}, nil
}
func (DirtyResultProbe) Census(context.Context) ([]execproc.ProcessIdentity, error) {
	return nil, nil
}

func SettingsWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}
