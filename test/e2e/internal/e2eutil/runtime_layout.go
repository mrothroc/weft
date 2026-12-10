package e2eutil

import (
	"strings"
	"testing"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func WorkerRuntime(t testing.TB, home string, env []string) runtimepath.Layout {
	t.Helper()
	layout, err := workerRuntime(home, env)
	if err != nil {
		t.Fatal(err)
	}
	return layout
}
func workerRuntime(home string, env []string) (runtimepath.Layout, error) {
	override := ""
	for _, pair := range env {
		if value, ok := strings.CutPrefix(pair, "HOME="); ok {
			home = value
		}
		if value, ok := strings.CutPrefix(pair, runtimepath.Env+"="); ok {
			override = value
		}
	}
	return runtimepath.Resolve(override, home)
}
