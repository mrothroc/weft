package maintenance

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/execproc"
)

func TestM0NativeChildSignalsReadiness(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "runtime")
	if err = os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), execproc.CLIWaitDelay)
	defer cancel()
	child := projectCensusChildForRoot(ctx, executable, root)
	output, err := child.CombinedOutput()
	if err != nil || !bytes.Contains(output, []byte("ready\n")) {
		t.Fatalf("child readiness: %v; output: %s", err, output)
	}
}
