package admissionstore

import (
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func TestMain(m *testing.M) { os.Exit(runtimeenv.Run(m.Run)) }

func TestProviderJournalSubprocessesHavePrivateHome(t *testing.T) {
	if os.Getenv(runtimeenv.MarkerEnv) != "1" || os.Getenv("WEFT_HOME") != filepath.Join(os.Getenv("HOME"), ".weft") {
		t.Fatal("journal subprocess fixtures lack private HOME and WEFT_HOME")
	}
}
