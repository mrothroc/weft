package maintenance

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/testutil/runtimeenv"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestM0HostStartupAndLateCaller(t *testing.T) {
	runtimeenv.SetRuntimeRoot(t)
	root := t.TempDir()
	ctx, finish, err := StartHost(t.Context(), root, "request")
	if err != nil {
		t.Fatal(err)
	}
	registry, err := hostRegistry()
	if err != nil {
		t.Fatal(err)
	}
	lock := publishCohortIntent(t, registry, Intent{ID: "host-plan", Digest: "digest", Interests: []Interest{{Root: root, Sources: []string{"source"}}}})
	_, _, err = StartHost(t.Context(), root, "worker")
	requireCohortRefusal(t, err)
	_, err = EnterHost(ctx, root)
	requireCohortRefusal(t, err)
	requireCohortRefusal(t, lock.CheckQuiescent(t.Context(), Census{Complete: true}))
	if err = finish(); err != nil {
		t.Fatal(err)
	}
	if err = lock.CheckQuiescent(t.Context(), Census{Complete: true}); err != nil {
		t.Fatal(err)
	}
	_, err = EnterHost(ctx, root)
	requireCohortRefusal(t, err)
}
func TestM0HostUnclassifiedSourceRefuses(t *testing.T) {
	runtimeenv.SetRuntimeRoot(t)
	registry, err := hostRegistry()
	if err != nil {
		t.Fatal(err)
	}
	publishCohortIntent(t, registry, Intent{ID: "host-plan", Digest: "digest", Interests: []Interest{{Root: t.TempDir(), Sources: []string{"source"}}}})
	_, _, err = StartHost(t.Context(), t.TempDir(), "request")
	requireCohortRefusal(t, err)
}
func TestM0RuntimeRootsHaveIndependentIntents(t *testing.T) {
	original := runtimeenv.SetRuntimeRoot(t)
	root := t.TempDir()
	registry, err := hostRegistry()
	if err != nil {
		t.Fatal(err)
	}
	publishCohortIntent(t, registry, Intent{ID: "host-plan", Digest: "digest", Interests: []Interest{{Root: root, Sources: []string{"source"}}}})
	runtimeenv.SetRuntimeRoot(t)
	_, finish, err := StartHost(t.Context(), root, "worker")
	if err != nil {
		t.Fatal(err)
	}
	if err = finish(); err != nil {
		t.Fatal(err)
	}
	t.Setenv(runtimepath.Env, original)
	_, _, err = StartHost(t.Context(), root, "worker")
	requireCohortRefusal(t, err)
}
func TestM0CorruptIndexRefusesBeforeStart(t *testing.T) {
	r, i, _ := cohortFixture(t)
	if err := os.WriteFile(filepath.Join(r.directory, "index.json"), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	called := false
	err := r.WithStart(context.Background(), i, "request", func(context.Context) error { called = true; return nil })
	var refusal *Refusal
	if !errors.As(err, &refusal) || called {
		t.Fatalf("corrupt index admitted an effect: called=%v err=%v", called, err)
	}
}

func TestM0UnclassifiedExistingCohortRefusesReadiness(t *testing.T) {
	runtimeenv.SetRuntimeRoot(t)
	_, finish, err := StartHost(t.Context(), t.TempDir(), "connection")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := finish(); err != nil {
			t.Error(err)
		}
	}()
	registry, err := hostRegistry()
	if err != nil {
		t.Fatal(err)
	}
	lock := publishCohortIntent(t, registry, Intent{ID: "plan", Digest: "digest", Interests: []Interest{{Root: t.TempDir(), Sources: []string{"source"}}}})
	requireCohortRefusal(t, lock.CheckQuiescent(t.Context(), Census{Complete: true}))
}

func TestM0UnclassifiedNonexistentRootStillInterlocks(t *testing.T) {
	r, _, intent := cohortFixture(t)
	interest := Interest{Root: filepath.Join(t.TempDir(), "future")}
	lease, err := r.Enroll(t.Context(), interest, "starter", true, "")
	if err != nil {
		t.Fatal("unclassified ordinary start refused before any exclusion", err)
	}
	if lease == nil {
		t.Fatal("missing pending-start record")
	}
	lock := publishCohortIntent(t, r, intent)
	requireCohortRefusal(t, lock.CheckQuiescent(t.Context(), Census{Complete: true}))
	_, err = r.Enroll(t.Context(), interest, "starter", true, "")
	requireCohortRefusal(t, err)
	if _, err = os.Stat(interest.Root); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("enrollment created the future source root", err)
	}
}
