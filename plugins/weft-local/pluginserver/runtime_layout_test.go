package pluginserver

import (
	"os"
	"testing"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func runtimeLayoutForTest(t testing.TB, home string) runtimepath.Layout {
	t.Helper()
	layout, err := runtimepath.Resolve(os.Getenv(runtimepath.Env), home)
	if err != nil {
		t.Fatal(err)
	}
	return layout
}
