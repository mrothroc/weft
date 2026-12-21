//go:build darwin

package procidentity

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"sort"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// resourceCoalitionID reads the resource slot of PROC_PIDCOALITIONINFO.
// Zero means unavailable and must never match another unavailable read.
func resourceCoalitionID(pid int) uint64 {
	const procPIDCoalitionInfo = 20
	var info [5]uint64
	n, _, errno := syscall.Syscall6(syscall.SYS_PROC_INFO, darwinProcInfoPIDInfo, uintptr(pid), procPIDCoalitionInfo, 0, uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info))
	runtime.KeepAlive(&info)
	if errno != 0 || n != unsafe.Sizeof(info) {
		return 0
	}
	return info[0]
}

// DetachedProcesses takes one table snapshot. A non-nil slice with an error
// contains the rows verified before or alongside incomplete observations.
func DetachedProcesses(ctx context.Context, after time.Time) ([]DetachedProcess, error) {
	host := resourceCoalitionID(os.Getpid())
	if host == 0 {
		return nil, ErrProcessUnverifiable
	}
	rows, err := darwinProcessList(ctx)
	if err != nil {
		return nil, err
	}
	return filterDetached(rows, after, host, resourceCoalitionID, systemDarwinReader().kinfo)
}

func filterDetached(rows []unix.KinfoProc, after time.Time, host uint64, coalition func(int) uint64, lookup func(int) (*unix.KinfoProc, error)) ([]DetachedProcess, error) {
	uid := os.Geteuid()
	eligible := func(k *unix.KinfoProc) bool {
		// Running, sleeping or stopped. Ignore creating, exiting and zombie rows.
		state := k.Proc.P_stat
		return k.Proc.P_pid > 1 && k.Eproc.Ppid == 1 && int(k.Eproc.Ucred.Uid) == uid &&
			state >= 2 && state <= 4 && k.Proc.P_flag&darwinWEXIT == 0
	}
	found := []DetachedProcess{}
	var incomplete error
	for i := range rows {
		row := &rows[i]
		if !eligible(row) {
			continue
		}
		pid := int(row.Proc.P_pid)
		birth, err := darwinStart(pid, row)
		if err != nil {
			incomplete = ErrProcessUnverifiable
			continue
		}
		if !birth.After(after) {
			continue
		}
		id := coalition(pid)
		if id == 0 {
			incomplete = ErrProcessUnverifiable
			continue
		}
		if id != host {
			continue
		}
		// Recheck the same instance after the separate coalition lookup.
		current, err := lookup(pid)
		if err != nil || current == nil {
			incomplete = ErrProcessUnverifiable
			continue
		}
		if !eligible(current) || current.Proc.P_pid != row.Proc.P_pid || current.Proc.P_starttime != row.Proc.P_starttime {
			continue
		}
		found = append(found, DetachedProcess{
			PID: pid, StartedAt: birth.UTC(),
			Executable:   unix.ByteSliceToString(current.Proc.P_comm[:]),
			CheckCommand: fmt.Sprintf("/bin/ps -p %d -o pid,ppid,lstart,comm", pid),
		})
	}
	sort.Slice(found, func(i, j int) bool { return found[i].PID < found[j].PID })
	return found, incomplete
}
