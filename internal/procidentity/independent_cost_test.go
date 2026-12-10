package procidentity

import (
	"context"
	"os"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
)

func TestM0IndependentForeignRowsNeedNoCapture(t *testing.T) {
	uid := int64(os.Geteuid())
	seeds := []NativeProcess{{Process: execproc.ProcessIdentity{PID: 42}, UID: uid}, {Process: execproc.ProcessIdentity{PID: 43}, UID: uid + 1}}
	captures := 0
	rows, read := independentCapturePlan(seeds, func(_ context.Context, row execproc.ProcessIdentity) NativeProcess {
		captures++
		if row.PID == 43 {
			t.Error("foreign UID triggered executable/argv acquisition")
		}
		return NativeProcess{Process: row, UID: uid}
	})
	for _, row := range rows {
		read(t.Context(), row)
	}
	if captures != 1 {
		t.Fatalf("captures=%d, want only the operator row", captures)
	}
}

func TestM0IndependentNativeMeasurement(t *testing.T) {
	started := time.Now()
	table, err := CaptureIndependentTable(t.Context())
	elapsed := time.Since(started)
	same, foreign := 0, 0
	for _, row := range table.Processes {
		if row.UID == table.OperatorUID {
			same++
		} else {
			foreign++
		}
	}
	perRow := time.Duration(0)
	if len(table.Processes) > 0 {
		perRow = elapsed / time.Duration(len(table.Processes))
	}
	t.Logf("native census rows=%d same_uid=%d other_uid=%d elapsed=%s mean_per_row=%s bound=%s", len(table.Processes), same, foreign, elapsed, perRow, independentTableTimeout)
	if err != nil {
		t.Fatalf("native census unavailable after %s: %v", elapsed, err)
	}
}

func TestM0IndependentRowReadCounts(t *testing.T) {
	const uid int64 = 501
	seeds := []NativeProcess{
		{Process: execproc.ProcessIdentity{PID: 41}, UID: uid},
		{Process: execproc.ProcessIdentity{PID: 42}, UID: uid},
		{Process: execproc.ProcessIdentity{PID: 43}, UID: uid},
		{Process: execproc.ProcessIdentity{PID: 44}, UID: uid + 1},
		{Process: execproc.ProcessIdentity{PID: 45}, UID: uid + 1},
	}
	argv, executable := map[int]int{}, map[int]int{}
	rows, read := independentCapturePlanForUID(seeds, func(_ context.Context, row execproc.ProcessIdentity) NativeProcess {
		argv[row.PID]++
		executable[row.PID]++
		return NativeProcess{Process: row, UID: uid, Identity: Identity{Exe: "/fixture/shared-image"}}
	}, uid)
	for _, row := range rows {
		observed := read(t.Context(), row)
		foreign := row.PID >= 44
		if foreign {
			if argv[row.PID] != 0 || executable[row.PID] != 0 || observed.UID != uid+1 || observed.Identity.Exe != "" {
				t.Fatalf("foreign row %d: argv=%d executable=%d observed=%+v", row.PID, argv[row.PID], executable[row.PID], observed)
			}
		} else if argv[row.PID] != 1 || executable[row.PID] != 1 || observed.UID != uid || observed.Identity.Exe != "/fixture/shared-image" || observed.ReadError != nil {
			t.Fatalf("operator row %d: argv=%d executable=%d observed=%+v", row.PID, argv[row.PID], executable[row.PID], observed)
		}
	}
}
