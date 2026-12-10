package cliartifact

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestGoBindingSameIdentityRewrite(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux binding reread policy")
	}
	dir, err := os.MkdirTemp(t.TempDir(), "binding-")
	if err != nil {
		t.Fatal(err)
	}
	logRewriteMount(t, dir)
	self := filepath.Join(dir, "shim")
	compilerDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	compiler := filepath.Join(compilerDir, executableName("go"))
	compilerBytes := []byte("compiler identity fixture")
	writeRewriteFile(t, openRewriteFile(t, compiler), compilerBytes)
	owner := bytesDigest([]byte("shim identity fixture"))
	binding := goOwnerBinding{Schema: 1, GoPath: compiler, GoSHA: bytesDigest(compilerBytes), OwnerSHA: owner}
	valid, err := json.Marshal(binding)
	if err != nil {
		t.Fatal(err)
	}
	file := openRewriteFile(t, filepath.Join(dir, goBindingFile))
	writeRewriteFile(t, file, valid)
	t.Cleanup(func() {
		goBindings.Lock()
		defer goBindings.Unlock()
		delete(goBindings.entries, self)
	})
	checkValid := func() {
		t.Helper()
		got, err := readGoOwnerBinding(self, owner)
		if err != nil || got.path != compiler || got.digest != binding.GoSHA {
			t.Fatalf("valid binding did not recover the compiler: got=%+v err=%v", got, err)
		}
	}
	checkValid()
	_, before, _ := statRewriteFile(t, file)
	invalid := bytes.Clone(valid)
	invalid[0] = '!'
	writeRewriteFile(t, file, invalid)
	_, after, native := statRewriteFile(t, file)
	logRewriteIdentity(t, before, after)
	if !native || before.dev != after.dev || before.inode != after.inode || before.size != after.size {
		t.Fatal("rewrite did not preserve device, inode and size")
	}
	readback := make([]byte, len(invalid))
	if _, err := file.ReadAt(readback, 0); err != nil || !bytes.Equal(readback, invalid) {
		t.Fatalf("fixture did not write the invalid binding: err=%v", err)
	}
	goBindings.Lock()
	goBindings.entries[self] = bindingCacheEntry{identity: after, owner: owner, binding: binding}
	goBindings.Unlock()
	t.Log("replayed the valid binding under the current native key")
	if got, err := readGoOwnerBinding(self, owner); err == nil || !strings.Contains(err.Error(), "invalid Go binding") {
		t.Errorf("stale decoded binding accepted or misclassified: got=%+v err=%v", got, err)
	}
	writeRewriteFile(t, file, valid)
	checkValid()
}
