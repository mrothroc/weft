//go:build darwin || linux

package singleshot

import (
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/testutil/e2ehost"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestSingleShotUsesCapstoneBinary(t *testing.T) {
	const version = "7851-capstone-control"
	binary := filepath.Join(t.TempDir(), "weft")
	if err := e2ehost.BuildBinary(t.Context(), e2eutil.FindRepoRoot(), binary, nil,
		"-ldflags=-X wefthq.dev/weft/internal/cli.Version="+version); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEFT_CAPSTONE_BINARY", binary)

	fixture := newSingleShotFixture(t, "commit")
	got := strings.TrimSpace(fixture.must(t, "--version"))
	if want := "weft version " + version; got != want {
		t.Fatalf("singleShotFixture.command ran the wrong binary: --version = %q, want %q", got, want)
	}
	t.Logf("selected CLI reported %q", got)
}
