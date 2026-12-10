//go:build unix

package cliexec

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	iexecutor "wefthq.dev/weft/internal/executor"
)

func TestCLIExecutorPrepareArgs(t *testing.T) {
	root := t.TempDir()
	record := filepath.Join(root, "argv")
	binary := filepath.Join(root, "fake")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"${0%/*}/argv\"\ncat >/dev/null\n"), 0700); err != nil {
		t.Fatal(err)
	}
	args := make([]string, 1, 8)
	args[0] = "base"
	e := &CLIExecutor{Binary: binary, Args: args, Stdin: true}
	calls := 0
	e.PrepareArgs = func(_ context.Context, workspace string, base []string) ([]string, error) {
		calls++
		base[0] = "local"
		return append(base, workspace), nil
	}
	quest := &iexecutor.Quest{}
	for _, workspace := range []string{root, root + "/other"} {
		// Use the workspace value as opaque callback input while keeping cwd usable.
		if err := os.MkdirAll(workspace, 0700); err != nil {
			t.Fatal(err)
		}
		events, err := e.Execute(t.Context(), workspace, quest)
		if err != nil {
			t.Fatal(err)
		}
		for range events {
		}
		data, err := os.ReadFile(record)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != "local\n"+workspace+"\n" {
			t.Fatalf("invocation args leaked: %q", data)
		}
		if !reflect.DeepEqual(e.Args, []string{"base"}) {
			t.Fatalf("callback mutated base recipe: %q", e.Args)
		}
	}
	if calls != 2 {
		t.Fatal(calls)
	}
	e.PrepareArgs = nil
	events, err := e.Execute(t.Context(), root, quest)
	if err != nil {
		t.Fatal(err)
	}
	for range events {
	}
	data, err := os.ReadFile(record)
	if err != nil || strings.TrimSpace(string(data)) != "base" {
		t.Fatalf("nil callback changed argv: %q %v", data, err)
	}
}
func TestCLIExecutorPrepareArgsRefusesBeforeLaunch(t *testing.T) {
	expected := errors.New("argument preparation refused")
	e := &CLIExecutor{Binary: "must-never-start", PrepareArgs: func(context.Context, string, []string) ([]string, error) { return nil, expected }}
	events, err := e.Execute(t.Context(), "", nil)
	if events != nil || !errors.Is(err, expected) {
		t.Fatal("prelaunch refusal lost", events, err)
	}
}
