package maintenance

import (
	"os"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestMaintenanceCapturedRuntimeUsesOwner(t *testing.T) {
	for _, override := range []bool{true, false} {
		t.Run(map[bool]string{true: "explicit", false: "home"}[override], func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			t.Setenv(runtimepath.Env, "")
			if override {
				runtimeenv.SetRuntimeRoot(t)
			}
			inputs := runtimepath.Capture()
			expected, err := runtimepath.Current(inputs)
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv(runtimepath.Env, "invalid-relative-runtime")
			t.Setenv("HOME", t.TempDir())
			t.Setenv("USERPROFILE", t.TempDir())
			directory, err := hostDirectory(inputs)
			if err != nil {
				t.Fatal(err)
			}
			if directory != filepath.Join(expected.Root, "maintenance") {
				t.Fatalf("journal escaped captured owner: %s", directory)
			}
			if _, err := os.Stat(directory); !os.IsNotExist(err) {
				t.Fatalf("location lookup created journal: %v", err)
			}
			registry, err := hostRegistry(inputs)
			if err != nil {
				t.Fatal(err)
			}
			if registry.directory != directory {
				t.Fatal("journal creation used a second runtime source")
			}
		})
	}
}

func TestMaintenanceCapturedInputsReachNestedAndPendingStarts(t *testing.T) {
	runtimeenv.SetRuntimeRoot(t)
	inputs := runtimepath.Capture()
	root := t.TempDir()
	t.Setenv(runtimepath.Env, "invalid-relative-runtime")
	ctx, finish, err := StartHost(t.Context(), root, "captured", inputs)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := finish(); err != nil {
			t.Error(err)
		}
	}()
	nested, closeNested, err := StartHost(ctx, root, "nested", inputs)
	if err != nil {
		t.Fatal(err)
	}
	if nested.Value(hostCohortKey{}) != ctx.Value(hostCohortKey{}) {
		t.Fatal("nested captured scope did not join the live cohort")
	}
	if err := closeNested(); err != nil {
		t.Fatal(err)
	}
	pending, err := PrepareHostStart(ctx, root, "pending", inputs)
	if err != nil {
		t.Fatal(err)
	}
	if err := pending.NotStarted(t.Context()); err != nil {
		t.Fatal(err)
	}
	child, closeChild, err := StartHostChild(ctx, root, "child", "", inputs)
	if err != nil {
		t.Fatal(err)
	}
	if child.Value(hostCohortKey{}) != ctx.Value(hostCohortKey{}) {
		t.Fatal("captured child fallback did not join the live cohort")
	}
	if err := closeChild(); err != nil {
		t.Fatal(err)
	}
}
