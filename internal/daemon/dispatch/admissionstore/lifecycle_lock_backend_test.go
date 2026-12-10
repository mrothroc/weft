//go:build unix || windows

package admissionstore

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestLifecycleLockExcludesIndependentHandles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lifecycle.lock")
	first, e := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = first.Close() }()
	second, e := os.OpenFile(path, os.O_RDWR, 0600)
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = second.Close() }()
	if held, e := tryEffectLock(first); e != nil || !held {
		t.Fatal("first lock failed", held, e)
	}
	if held, e := tryEffectLock(second); e != nil || held {
		t.Fatal("second owner admitted", held, e)
	}
	if e = first.Close(); e != nil {
		t.Fatal(e)
	}
	// Windows may release a closed handle's lock asynchronously; Unix must
	// reacquire immediately. The open-owner contention assertion stays strict.
	deadline := time.Now().Add(5 * time.Second)
	for {
		held, e := tryEffectLock(second)
		if e != nil {
			t.Fatal("reacquisition failed", e)
		}
		if held {
			break
		}
		if runtime.GOOS != "windows" || !time.Now().Before(deadline) {
			t.Fatal("closed owner blocked progress")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
