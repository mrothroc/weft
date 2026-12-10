package e2ehost

import (
	"debug/buildinfo"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestBuildAndVerify(t *testing.T) {
	t.Setenv("GOWORK", "off")
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "cmd", "weft"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"go.mod":           "module wefthq.dev/weft\n\ngo 1.24.0\n",
		"cmd/weft/main.go": "package main\nfunc main() {}\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	path, err := Build(root, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	binary, err := Resolve(path, root)
	if err != nil {
		t.Fatal(err)
	}
	info, err := buildinfo.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, setting := range info.Settings {
		if setting.Key == "-tags" && strings.Contains(setting.Value, "weft_test_host") {
			found = true
		}
	}
	if !found {
		t.Fatal("test host was built without weft_test_host")
	}
	for _, tc := range []struct{ name, path, root, want string }{
		{"relative manifest", "host.json", root, "must be absolute"},
		{"foreign checkout", path, t.TempDir(), "different checkout"},
		{"missing manifest", filepath.Join(t.TempDir(), "missing"), root, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Resolve(tc.path, tc.root)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want refusal %q, got %v", tc.want, err)
			}
		})
	}
	if err := os.Chmod(binary, 0700); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if _, err := Resolve(path, root); err == nil || !strings.Contains(err.Error(), "read-only executable") {
			t.Fatalf("writable binary accepted: %v", err)
		}
	}
	if err := os.WriteFile(binary, []byte("planted replacement"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(binary, 0500); err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve(path, root); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("modified binary accepted: %v", err)
	}
	if err := os.Remove(binary); err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve(path, root); err == nil {
		t.Fatal("missing binary accepted")
	}
}
