//go:build unix

package runtimepath

import (
	"os"
	"syscall"
	"testing"
)

type differentOwnerInfo struct {
	os.FileInfo
	stat syscall.Stat_t
}

func (i differentOwnerInfo) Sys() any { return &i.stat }

func TestRuntimeOverrideRejectsOtherOwner(t *testing.T) {
	root := privateTestRoot(t)
	info, err := os.Lstat(root)
	if err != nil {
		t.Fatal(err)
	}
	if !rootOwnedByUser(info) {
		t.Fatal("actual invoking-user directory refused")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("ownership metadata unavailable")
	}
	other := *stat
	other.Uid++
	if rootOwnedByUser(differentOwnerInfo{FileInfo: info, stat: other}) {
		t.Fatal("different UID accepted")
	}
}
