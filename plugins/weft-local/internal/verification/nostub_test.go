package verification

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestNoStub_TodoImplement(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "stub.go")
	os.WriteFile(f, []byte("package main\n\nfunc Do() {\n\t// TODO: implement\n}\n"), 0o644)

	ev := CheckNoStub(context.Background(), NoStubCheck{
		Description: "No TODO: implement",
		File:        "stub.go",
	}, dir)
	if ev.Passed {
		t.Error("expected check to fail for TODO: implement")
	}
}

func TestNoStub_RealImplementation(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "real.go")
	os.WriteFile(f, []byte("package main\n\nfunc Do() string {\n\treturn \"hello\"\n}\n"), 0o644)

	ev := CheckNoStub(context.Background(), NoStubCheck{
		Description: "No stubs in real.go",
		File:        "real.go",
	}, dir)
	if !ev.Passed {
		t.Errorf("expected check to pass, got: %s", ev.Stderr)
	}
}

func TestNoStub_PanicNotImplemented(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "panic.go")
	os.WriteFile(f, []byte("package main\n\nfunc Do() {\n\tpanic(\"not implemented\")\n}\n"), 0o644)

	ev := CheckNoStub(context.Background(), NoStubCheck{
		Description: "No panic stubs",
		File:        "panic.go",
	}, dir)
	if ev.Passed {
		t.Error("expected check to fail for panic(\"not implemented\")")
	}
}

func TestNoStub_FileNotFound(t *testing.T) {
	ev := CheckNoStub(context.Background(), NoStubCheck{
		Description: "Check missing file",
		File:        "nonexistent.go",
	}, t.TempDir())
	if ev.Passed {
		t.Error("expected check to fail for nonexistent file")
	}
}

func TestNoStub_TodoPattern(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "todo.go")
	os.WriteFile(f, []byte("package main\n\n// TODO: clean up later\nfunc Do() string { return \"ok\" }\n"), 0o644)

	ev := CheckNoStub(context.Background(), NoStubCheck{
		Description: "No TODO comments in todo.go",
		File:        "todo.go",
		Pattern:     "TODO",
	}, dir)
	if ev.Passed {
		t.Error("expected check to fail for TODO comment")
	}
}

func TestNoStub_NoFile_Advisory(t *testing.T) {
	ev := CheckNoStub(context.Background(), NoStubCheck{
		Description: "Advisory check with no file",
	}, t.TempDir())
	if !ev.Passed {
		t.Error("expected advisory check to pass when no file specified")
	}
}
