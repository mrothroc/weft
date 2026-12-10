//go:build darwin

package procidentity

import (
	"context"
	"errors"
	"fmt"
	"math"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
	"wefthq.dev/weft/core/execproc"
)

// Three fetches tolerate transient table growth without allowing process churn
// to keep a census alive indefinitely, even when its context has no deadline.
const darwinProcessListMaxAttempts = 3

// XNU already adds five rows to a size query. Rather than a fixed reserve, the
// fetch keeps headroom proportional to the queried table and doubles it on each
// ENOMEM retry. A gate host that forks compilers, git and tests grows the table
// between the size query and the fetch; a five-row reserve exhausted the three
// attempts and latched the census unknown under load.
const (
	// darwinProcessListSlackFloor is the minimum spare-row headroom, so small
	// tables still tolerate growth without an immediate retry.
	darwinProcessListSlackFloor = 64

	// darwinProcessListSlackDivisor scales the spare rows with the queried
	// table size, so a large table gets proportionally more headroom.
	darwinProcessListSlackDivisor = 8
)

// DarwinProcessListIncoherentError means the table kept growing through the
// finite fetch budget. It wraps ENOMEM and remains a sticky census failure:
// censusListError only admits EIO/EINTR/EAGAIN as recoverable outages.
type DarwinProcessListIncoherentError struct {
	Attempts int
}

func (e *DarwinProcessListIncoherentError) Error() string {
	return fmt.Sprintf("kern.proc.all could not be read coherently after %d attempts: %v", e.Attempts, unix.ENOMEM)
}

func (e *DarwinProcessListIncoherentError) Unwrap() error { return unix.ENOMEM }

// A nil buffer queries the byte size; a non-nil buffer fetches rows and returns
// the byte count written. Passing the seam per call keeps concurrent censuses
// independent, without mutating a shared syscall variable.
func fetchDarwinProcessList(ctx context.Context, sysctl func([]unix.KinfoProc) (uintptr, error), r *execproc.CensusDiagnosticRecorder) ([]unix.KinfoProc, error) {
	var buf []unix.KinfoProc
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		r.RecordFetchAttempts(uint64(attempt))
		r.Begin(execproc.CensusAcquisitionQuery)
		size, err := sysctl(nil)
		r.End(execproc.CensusAcquisitionQuery)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		if err != nil {
			return nil, err
		}
		if size == 0 {
			return nil, nil
		}
		if size%unix.SizeofKinfoProc != 0 {
			return nil, fmt.Errorf("kern.proc.all returned invalid byte size %d", size)
		}
		// Bound the conversion before allocating.
		if size > math.MaxInt {
			return nil, fmt.Errorf("kern.proc.all byte size %d overflows buffer", size)
		}
		rows := int(size) / unix.SizeofKinfoProc
		headroom := rows / darwinProcessListSlackDivisor
		if headroom < darwinProcessListSlackFloor {
			headroom = darwinProcessListSlackFloor
		}
		// Double the headroom on each retry after an ENOMEM, within the attempt cap.
		headroom <<= attempt - 1
		if rows > math.MaxInt-headroom {
			return nil, fmt.Errorf("kern.proc.all byte size %d overflows buffer", size)
		}
		needed := rows + headroom
		if len(buf) < needed {
			buf = make([]unix.KinfoProc, needed)
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		r.Begin(execproc.CensusAcquisitionRead)
		size, err = sysctl(buf)
		r.End(execproc.CensusAcquisitionRead)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		if errors.Is(err, unix.ENOMEM) {
			if attempt >= darwinProcessListMaxAttempts {
				return nil, &DarwinProcessListIncoherentError{Attempts: attempt}
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		if size%unix.SizeofKinfoProc != 0 || size/unix.SizeofKinfoProc > uintptr(len(buf)) {
			return nil, fmt.Errorf("kern.proc.all returned invalid fetched byte size %d", size)
		}
		return buf[:size/unix.SizeofKinfoProc], nil
	}
}

// x/sys v0.37.0 exposes Syscall6 and SYS___SYSCTL; SysctlRaw owns its
// allocation, so cannot accept our reusable buffer. The fixed MIB is
// CTL_KERN, KERN_PROC, KERN_PROC_ALL, argument 0 (all processes).
func darwinProcessTableSysctl(buf []unix.KinfoProc) (uintptr, error) {
	mib := [4]int32{unix.CTL_KERN, 14, 0, 0}
	var data *unix.KinfoProc
	size := uintptr(len(buf)) * unix.SizeofKinfoProc
	if len(buf) > 0 {
		data = &buf[0]
	}
	_, _, errno := unix.Syscall6(unix.SYS___SYSCTL,
		uintptr(unsafe.Pointer(&mib[0])), uintptr(len(mib)),
		uintptr(unsafe.Pointer(data)), uintptr(unsafe.Pointer(&size)), 0, 0)
	runtime.KeepAlive(buf)
	if errno != 0 {
		return size, errno
	}
	return size, nil
}
