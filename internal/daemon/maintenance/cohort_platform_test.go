package maintenance

import (
	"errors"
	"os"
	"testing"

	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func TestM0UnsupportedHostDoesNotCreateIndex(t *testing.T) {
	runtimeenv.SetRuntimeRoot(t)
	if err := unsupportedHostStartup(); err != nil {
		t.Fatal(err)
	}
	directory, err := hostDirectory()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("passive startup created metadata: %v", err)
	}
}
func TestM0UnsupportedHostHonorsExistingIntent(t *testing.T) {
	runtimeenv.SetRuntimeRoot(t)
	registry, err := hostRegistry()
	if err != nil {
		t.Fatal(err)
	}
	publishCohortIntent(t, registry, Intent{ID: "plan", Digest: "digest", Interests: []Interest{{Root: t.TempDir(), Sources: []string{"source"}}}})
	requireCohortRefusal(t, unsupportedHostStartup())
}
