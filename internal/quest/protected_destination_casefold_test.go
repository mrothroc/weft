package quest

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/storepaths"
)

func TestQuestDestinationReservedNamesCaseFoldBeforeOpen(t *testing.T) {
	for _, name := range []string{"DAEMON.DB", "sdlc.DB", "DaEmOn.Db", "SDLC.db"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), name)
			// The absent target exercises the own-kind permission before any opener.
			if err := QuestDestinationKind(path, nil); !errors.Is(err, storepaths.ErrProtectedDestination) {
				t.Fatalf("case-variant reserved destination accepted before open: %s: %v", name, err)
			}
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("kind inspection created target", err)
			}
		})
	}
}
