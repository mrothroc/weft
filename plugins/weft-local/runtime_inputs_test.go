package weftlocal

import (
	"testing"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestPluginRuntimeInputs(t *testing.T) {
	input := runtimepath.Inputs{Home: "selected-home", AuthorityDir: "selected-authority", Environment: []string{"PATH=selected"}}
	p := &Plugin{}
	WithRuntimeInputs(input)(p)
	input.Environment[0] = "PATH=changed"
	got := p.RuntimeInputs()
	if got.Home != "selected-home" || got.AuthorityDir != "selected-authority" || got.Environment[0] != "PATH=selected" {
		t.Fatal("plugin lost composition inputs")
	}
	got.Environment[0] = "PATH=changed-again"
	if p.RuntimeInputs().Environment[0] != "PATH=selected" {
		t.Fatal("plugin exposed mutable environment")
	}
}
