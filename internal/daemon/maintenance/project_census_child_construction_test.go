package maintenance

import (
	"context"
	"os"
	"os/exec"
	"testing"
	"wefthq.dev/weft/internal/worker/runtimepath"

	"wefthq.dev/weft/core/execproc"
)

func projectCensusNativeChild(ctx context.Context, executable string) *exec.Cmd {
	child := exec.CommandContext(ctx, executable, "-test.run=^TestM0ProjectCensusNativeChild$", "--", "m0-native-child")
	execproc.ConfigureCommand(child)
	return child
}

func TestM0NativeChildCommandContext(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	child := projectCensusNativeChild(ctx, executable)
	if err = child.Start(); err != nil {
		t.Fatal("native child construction:", err)
	}
	// Construction is the contract under test. Cancel and reap this owned child;
	// successful completion need not race the race detector's exit delay.
	cancel()
	if err = child.Wait(); err != nil && ctx.Err() == nil {
		t.Fatal("native child cleanup:", err)
	}
}

func projectCensusChildForRoot(ctx context.Context, executable, root string) *exec.Cmd {
	child := projectCensusNativeChild(ctx, executable)
	child.Dir = root
	child.Env = append(child.Environ(), runtimepath.Env+"="+root)
	return child
}
