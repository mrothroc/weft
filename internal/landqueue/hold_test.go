package landqueue

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	wire "wefthq.dev/weft/core/plugin/daemonproto"
)

func holdTestScope() wire.GitLandScope {
	return wire.GitLandScope{Project: "project", Repository: "repo", TargetRef: "refs/heads/main"}
}

func TestHoldSetStatusRelease(t *testing.T) {
	dir, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	store := NewHoldStore(dir)
	scope := holdTestScope()

	if f := store.Check(t.Context(), scope); f != nil {
		t.Fatalf("unset hold refused: %+v", f)
	}
	hold, err := store.Set(t.Context(), scope, "deploy window", "operator")
	if err != nil {
		t.Fatal(err)
	}
	if !hold.Active || hold.Revision != 1 || hold.Reason != "deploy window" || hold.SetAt == "" {
		t.Fatalf("set hold = %+v", hold)
	}
	f := store.Check(t.Context(), scope)
	if f == nil || f.Outcome != Refused || f.Reason != Held || f.NextStep == "" {
		t.Fatalf("active hold check = %+v", f)
	}
	if _, err = store.Release(t.Context(), scope, 99); err == nil {
		t.Fatal("stale release removed the active hold")
	}
	if f = store.Check(t.Context(), scope); f == nil {
		t.Fatal("stale release cleared the hold")
	}
	released, err := store.Release(t.Context(), scope, 1)
	if err != nil {
		t.Fatal(err)
	}
	if released.Active || released.Revision != 2 {
		t.Fatalf("released hold = %+v", released)
	}
	if f = store.Check(t.Context(), scope); f != nil {
		t.Fatalf("released hold still refuses: %+v", f)
	}
}

func TestHoldSetIgnoresLeftoverTemporaryFile(t *testing.T) {
	dir, j := holdQueue(t)
	store := NewHoldStore(dir)
	scope := j.Manifest.Scope
	leftover := "." + store.name(scope)
	if err := dir.WriteFile(leftover, []byte("interrupted write"), 0600); err != nil {
		t.Fatal(err)
	}
	if hold, err := store.Set(t.Context(), scope, "deploy", "operator"); err != nil || !hold.Active {
		t.Fatalf("leftover temporary file blocked Set: %+v, %v", hold, err)
	}
}

func TestHoldStatusRefusesOversizedAndTrailingData(t *testing.T) {
	dir, j := holdQueue(t)
	store := NewHoldStore(dir)
	scope := j.Manifest.Scope
	data, err := json.Marshal(Hold{Version: 1, Target: scope})
	if err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{" {}", strings.Repeat(" ", 1<<20)} {
		if err = dir.WriteFile(store.name(scope), append(slices.Clone(data), suffix...), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err = store.Status(scope); err == nil {
			t.Errorf("accepted invalid hold file with %d trailing bytes", len(suffix))
		}
	}
}
