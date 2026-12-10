package process

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestExecutionLoaderParity(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	data := []byte(executionFixture("{session_affinity: alpha, model: 'fixture:high'}"))
	if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), data, 0600); err != nil {
		t.Fatal(err)
	}
	direct, err := ParseProcessYAML(data)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(context.Background(), root, "")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(loaded.States, direct.States) {
		t.Fatal("active loader lost execution settings")
	}
}
