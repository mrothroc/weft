package cli

import (
	"os"
	"testing"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func runtimeLayoutForTest(t testing.TB, home string, supplied ...runtimepath.Inputs) runtimepath.Layout {
	t.Helper()
	var override string
	if len(supplied) > 0 {
		override = supplied[0].RuntimeDir
	} else {
		override = os.Getenv(runtimepath.Env)
	}
	layout, err := runtimepath.Resolve(override, home)
	if err != nil {
		t.Fatal(err)
	}
	return layout
}
