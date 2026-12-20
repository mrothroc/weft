package docregions

import (
	"fmt"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/gatecache"
)

func TestVerifyGeneratorCache(t *testing.T) {
	root := newGitRepo(t)
	gen := writeExecutable(t, root, "gen.sh", "#!/bin/sh\necho \"$GOCACHE $GOMODCACHE\"\n")
	writeFile(t, root, "docs/a.md", regionText("a", "/host/build /host/mod"), 0644)
	gitAdd(t, root, "docs/a.md")
	writeRegistry(t, root, fmt.Sprintf(`version: 1
generators:
  a: {command: [%q], description: cache fixture, target: docs/a.md, timeout: 5s}
`, gen))
	opts := Options{PrepareCache: func() (gatecache.Paths, error) { return gatecache.Paths{Build: "/host/build", Mod: "/host/mod"}, nil }}
	if report := Verify(t.Context(), root, opts); report.ExitCode != ExitCurrent {
		t.Fatal(report)
	}
}
