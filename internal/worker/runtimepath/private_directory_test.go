//go:build unix

package runtimepath

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPrivateDirectoryChainSymlinkAncestors(t *testing.T) {
	for _, kind := range []string{"absolute", "relative", "real"} {
		t.Run(kind, func(t *testing.T) {
			base, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			physical := filepath.Join(base, "home")
			if err := os.Mkdir(physical, 0755); err != nil {
				t.Fatal(err)
			}
			home := physical
			if kind != "real" {
				home = filepath.Join(base, "alias")
				target := physical
				if kind == "relative" {
					target = "home"
				}
				if err := os.Symlink(target, home); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(home, "state", "private")
			for range 2 {
				if err := EnsurePrivateDirectory(path); err != nil {
					t.Fatalf("create/reopen through %s symlink: %v", kind, err)
				}
			}
			for _, suffix := range []string{"state", filepath.Join("state", "private")} {
				info, err := os.Stat(filepath.Join(physical, suffix))
				if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
					t.Fatalf("private suffix %s: %v %v", suffix, info, err)
				}
			}
			info, err := os.Stat(physical)
			if err != nil || info.Mode().Perm() != 0755 {
				t.Fatalf("existing ancestor changed: %v %v", info, err)
			}
		})
	}
}
