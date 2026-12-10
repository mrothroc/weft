//go:build darwin && arm64

package procidentity

import (
	"encoding/binary"
	"os/exec"
	"syscall"
	"testing"
)

func TestAuditSignalRejectsStaleVersion(t *testing.T) {
	cmd := exec.Command("/bin/sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	row, err := readSignalAuditIdentity(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	version := uint32(row[168]) | uint32(row[169])<<8 | uint32(row[170])<<16 | uint32(row[171])<<24
	pid := binary.LittleEndian.Uint32(row[12:16])
	if int64(pid) != int64(cmd.Process.Pid) {
		t.Fatal("kernel returned another process")
	}
	token := [8]uint32{5: pid, 7: version ^ 0x80000000}
	if err := sendSignalAuditToken(&token); err != syscall.ESRCH {
		t.Fatalf("stale version signal: %v", err)
	}
	if err := cmd.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatal("stale version killed test child:", err)
	}
}
