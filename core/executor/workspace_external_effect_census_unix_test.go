//go:build unix

package executor

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
)

func TestExternalEffectCensusIgnoresSiblingAdministration(t *testing.T) {
	_, ws := resultFixture(t)
	common := ws.ManagedIdentity.RepositoryCommonDir
	release, err := lockWorktreeCommonDirectory(t.Context(), common)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	sibling := filepath.Join(common, "worktrees", "partially written")
	if err := os.Mkdir(sibling, 0700); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.RemoveAll(sibling); err != nil {
			t.Error(err)
		}
	}()
	baselineWrite(t, filepath.Join(sibling, "gitdir"), []byte(filepath.Join(t.TempDir(), ".git")+"\n"), 0600)
	baselineWrite(t, filepath.Join(sibling, "commondir"), nil, 0600)
	lock := filepath.Join(common, "refs", "heads", "sibling.lock")
	baselineWrite(t, lock, nil, 0600)
	defer func() {
		if err := os.Remove(lock); err != nil {
			t.Error(err)
		}
	}()

	ctx := WithExternalEffectCheckOptions(context.Background(), ExternalEffectCheckOptions{Timeout: 3 * time.Second})
	engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) { return gate.StageOutput{}, nil }}
	if err := runCensusFixture(ctx, ws, engine); err != nil || engine.calls != 1 {
		t.Fatalf("sibling's transient administration blocked own baseline: calls=%d err=%v", engine.calls, err)
	}
}
