//go:build darwin

package procidentity

import (
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

func TestDarwinProcessListNative(t *testing.T) {
	rows, err := darwinProcessList(t.Context())
	if err != nil {
		baseline, baselineErr := unix.SysctlRaw("kern.proc.all")
		t.Fatalf("owned fetch: %v; x/sys SysctlRaw control: %d bytes, %v", err, len(baseline), baselineErr)
	}
	for _, row := range rows {
		if int(row.Proc.P_pid) == os.Getpid() {
			return
		}
	}
	t.Fatal("native process list omitted test process")
}
