package main

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/plugin/initdiag"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestChildInputsRefreshAcrossInvocations(t *testing.T) {
	t.Setenv(runtimepath.Env, "")
	t.Setenv("WEFT_ADHOC_ISSUER_INSPECTION", "unsupported-fixture")
	var previous childInvocation
	for n := 0; n < 2; n++ {
		home, cwd := t.TempDir(), t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		t.Chdir(cwd)
		i := newChildInvocation()
		err := i.runWithTrace(context.Background(), initdiag.NewTrace(io.Discard, nil))
		if err == nil || !strings.Contains(err.Error(), "unsupported issuer inspection mode") {
			t.Fatalf("child entry not reached: %v", err)
		}
		physical, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if i.inputs.Paths.Home != home || i.inputs.WorkingDir != physical {
			t.Fatal("child retained another invocation HOME/cwd")
		}
		layout, err := i.inputs.Paths.Layout()
		if err != nil {
			t.Fatal(err)
		}
		want, werr := runtimepath.Resolve("", home)
		if werr != nil {
			t.Fatal(werr)
		}
		if layout.Root != want.Root {
			t.Fatal("child selected another HOME")
		}
		if n > 0 && (previous.inputs.Paths.Home == home || previous.inputs.WorkingDir == physical) {
			t.Fatal("child cached inputs")
		}
		previous = i
	}
}
