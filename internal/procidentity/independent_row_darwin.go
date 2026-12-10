//go:build darwin

package procidentity

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"

	"golang.org/x/sys/unix"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/timefmt"
)

func independentExistence(pid int) error { return censusExistence(pid) }
func captureIndependentDarwin(ctx context.Context, row execproc.ProcessIdentity, reader darwinReader, watch darwinWatch) NativeProcess {
	ctx, cancel := context.WithTimeout(ctx, captureTimeout)
	defer cancel()
	observed := NativeProcess{Process: row, UID: -1}
	var raw []byte
	readArgs := reader.args
	reader.args = func(pid int) ([]byte, error) {
		data, err := readArgs(pid)
		if err == nil {
			raw = data
		}
		return data, err
	}
	if err := ctx.Err(); err != nil {
		observed.ReadError = err
		return observed
	}
	identity, witness, err := probeDarwinEvidence(row.PID, reader)
	observed.Identity = identity
	if witness.kp != nil && int(witness.kp.Proc.P_pid) == row.PID {
		observed.UID = int64(witness.kp.Eproc.Ucred.Uid)
	}
	born, parseErr := timefmt.Parse(row.Birth)
	if witness.kp == nil || parseErr != nil || !witness.started.Equal(born) || int(witness.kp.Proc.P_pid) != row.PID || int(witness.kp.Eproc.Ppid) != row.ParentPID || int(witness.kp.Eproc.Pgid) != row.Group {
		observed.UID = -1
		err = errors.Join(err, ErrProcessUnverifiable)
	} else if errors.Is(err, ErrProcessNotExec) && witness.kp.Proc.P_flag&darwinSUGID != 0 {
		err = errors.Join(err, ErrProcessUnverifiable)
	}
	if err == nil {
		observed.Argv0, err = independentDarwinArgv0(raw)
	}
	observed.ReadError = err
	return observed
}

func darwinExecCredentials(kp *unix.KinfoProc) string {
	p, u := kp.Eproc.Pcred, kp.Eproc.Ucred
	return fmt.Sprint(p.P_ruid, p.P_svuid, p.P_rgid, p.P_svgid, u.Uid, u.Ngroups, u.Groups)
}

func resolveIndependentExec(ctx context.Context, row NativeProcess) (Identity, string, error) {
	credentials := row.pendingExecState().credentials
	reader := systemDarwinReader()
	readKinfo, readArgs := reader.kinfo, reader.args
	reader.kinfo = func(pid int) (*unix.KinfoProc, error) {
		kp, err := readKinfo(pid)
		if err != nil {
			return nil, err
		}
		birth, err := darwinStart(pid, kp)
		if err != nil || timefmt.Format(birth) != row.Process.Birth || int(kp.Proc.P_pid) != pid ||
			int(kp.Eproc.Ppid) != row.Process.ParentPID || int(kp.Eproc.Pgid) != row.Process.Group ||
			int64(kp.Eproc.Ucred.Uid) != row.UID || kp.Proc.P_flag&darwinSUGID != 0 || darwinExecCredentials(kp) != credentials {
			return nil, ErrProcessUnverifiable
		}
		return kp, nil
	}
	reader.readError = func(pid int, err error) error {
		if errors.Is(err, ErrProcessUnverifiable) {
			return err
		}
		return goneOrErr(pid, err)
	}
	var argv []byte
	reader.args = func(pid int) ([]byte, error) {
		var err error
		argv, err = readArgs(pid)
		return argv, err
	}
	// A vanished watch gets one kernel recheck inside capture. If that
	// still needs an event, keep the row unresolved.
	noWatch := func(context.Context) error { return ErrProcessUnverifiable }
	identity, _, err := captureDarwinEvidence(ctx, row.Process.PID, reader, watchDarwinProcess, noWatch, true)
	if err != nil {
		return Identity{}, "", err
	}
	argv0, err := independentDarwinArgv0(argv)
	return identity, argv0, err
}

// Validate the actual argument vector, not merely the executable prefix of the
// procargs block. Argument-read errno/lifecycle policy remains with the shared native probe.
func independentDarwinArgv0(raw []byte) (string, error) {
	if len(raw) < 5 {
		return "", ErrProcessUnverifiable
	}
	count := int(binary.LittleEndian.Uint32(raw[:4]))
	if count < 1 || count > len(raw) {
		return "", ErrProcessUnverifiable
	}
	tail := raw[4:]
	end := bytes.IndexByte(tail, 0)
	if end < 1 {
		return "", ErrProcessUnverifiable
	}
	tail = bytes.TrimLeft(tail[end+1:], "\x00")
	vector := tail
	for range count {
		end = bytes.IndexByte(tail, 0)
		if end < 0 {
			return "", ErrProcessUnverifiable
		}
		tail = tail[end+1:]
	}
	return independentArgv0(vector[:len(vector)-len(tail)])
}

func independentReadPlan(ctx context.Context) ([]execproc.ProcessIdentity, func(context.Context, execproc.ProcessIdentity) NativeProcess, error) {
	return independentDarwinPlan(ctx, darwinProcessList, nil)
}
func independentDarwinPlan(ctx context.Context, list func(context.Context) ([]unix.KinfoProc, error), capture func(context.Context, execproc.ProcessIdentity) NativeProcess) ([]execproc.ProcessIdentity, func(context.Context, execproc.ProcessIdentity) NativeProcess, error) {
	return independentDarwinPlanWithReader(ctx, list, capture, systemDarwinReader())
}
func independentDarwinPlanWithReader(ctx context.Context, list func(context.Context) ([]unix.KinfoProc, error), capture func(context.Context, execproc.ProcessIdentity) NativeProcess, reader darwinReader) ([]execproc.ProcessIdentity, func(context.Context, execproc.ProcessIdentity) NativeProcess, error) {
	owners := make(map[int]int64)
	frozen := make(map[int]unix.KinfoProc)
	snapshot, err := darwinCensusSnapshot(ctx, nil, func(ctx context.Context) ([]unix.KinfoProc, error) {
		rows, err := list(ctx)
		for _, row := range rows {
			owners[int(row.Proc.P_pid)] = int64(row.Eproc.Ucred.Uid)
			frozen[int(row.Proc.P_pid)] = row
		}
		return rows, err
	}, darwinProcessSnapshot)
	if err != nil {
		return nil, nil, err
	}
	var seeds []NativeProcess
	for _, raw := range snapshot.(*rawCensusSnapshot).rows {
		row := raw.identity
		if !raw.birth.IsZero() {
			row.Birth = timefmt.Format(raw.birth)
		}
		uid, ok := owners[row.PID]
		if !ok {
			uid = -1
		}
		seeds = append(seeds, NativeProcess{Process: row, UID: uid, ReadError: raw.err})
	}
	if capture == nil {
		capture = func(ctx context.Context, row execproc.ProcessIdentity) NativeProcess {
			local := reader
			first := true
			kp := frozen[row.PID]
			local.kinfo = func(pid int) (*unix.KinfoProc, error) {
				if first && pid == row.PID {
					first = false
					return &kp, nil
				}
				return reader.kinfo(pid)
			}
			return captureIndependentDarwin(ctx, row, local, watchDarwinProcess)
		}
	}
	rows, read := independentCapturePlanForUID(seeds, capture, int64(reader.effectiveUID()))
	return rows, read, nil
}
