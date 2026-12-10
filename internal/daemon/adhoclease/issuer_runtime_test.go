package adhoclease_test

import (
	"os"
	"testing"

	"wefthq.dev/weft/internal/testutil/runtimeenv"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestMain(m *testing.M) { os.Exit(runtimeenv.Run(m.Run)) }

func TestAdhocReferenceAuthorityHomeIsolation(t *testing.T) {
	if os.Getenv(runtimeenv.MarkerEnv) != "1" {
		t.Fatal("ad hoc authority tests require runtimeenv.Run in TestMain")
	}
	if _, err := runtimepath.AuthorityRoot(); err != nil {
		t.Fatal(err)
	}
}
