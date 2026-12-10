//go:build linux

package procidentity

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/timefmt"
)

func independentExistence(pid int) error { return censusExistence(pid) }
func independentLinuxCredentials(pid int) (int64, string, error) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return -1, "", err
	}
	uid := int64(-1)
	var credentials strings.Builder
	for _, line := range strings.Split(string(raw), "\n") {
		name, values, _ := strings.Cut(line, ":")
		switch name {
		case "Uid":
			fields := strings.Fields(values)
			if len(fields) != 4 {
				return -1, "", ErrProcessUnverifiable
			}
			effective, err := strconv.ParseUint(fields[1], 10, 32)
			if err != nil {
				return -1, "", err
			}
			uid = int64(effective)
			fallthrough
		case "Gid", "Groups", "CapInh", "CapPrm", "CapEff", "CapBnd", "CapAmb":
			credentials.WriteString(line)
			credentials.WriteByte('\n')
		}
	}
	if uid < 0 {
		return -1, "", ErrProcessUnverifiable
	}
	return uid, credentials.String(), nil
}

func independentLinuxWitness(pid int, boot int64) (execproc.ProcessIdentity, int64, string, error) {
	fields, err := linuxStatFields(pid)
	if err != nil {
		return execproc.ProcessIdentity{}, -1, "", goneOrErr(pid, err)
	}
	row, state := linuxIndependentExecState(pid, fields, boot)
	uid, credentials, err := independentLinuxCredentials(pid)
	if err != nil {
		return row, -1, "", goneOrErr(pid, errors.Join(state, err))
	}
	return row, uid, credentials, state
}

func captureIndependentProcess(ctx context.Context, row execproc.ProcessIdentity, boot int64) NativeProcess {
	pid := row.PID
	observed := NativeProcess{Process: row, UID: -1}
	if err := ctx.Err(); err != nil {
		observed.ReadError = err
		return observed
	}
	before, uid, credentials, state := independentLinuxWitness(pid, boot)
	if errors.Is(state, ErrProcessGone) {
		observed.ReadError = state
		return observed
	}
	if before.PID != pid || before.Birth != row.Birth || before.ParentPID != row.ParentPID || before.Group != row.Group || uid < 0 {
		observed.ReadError = errors.Join(state, ErrProcessUnverifiable)
		return observed
	}
	var identity Identity
	var argv0 string
	var imageErr error
	if state == nil {
		identity, imageErr = Capture(ctx, pid)
		if imageErr == nil {
			raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
			if err == nil {
				argv0, err = independentArgv0(raw)
			}
			live, e := Capture(ctx, pid)
			imageErr = errors.Join(err, e)
			if live != identity || timefmt.Format(identity.StartedAt) != row.Birth {
				imageErr = errors.Join(imageErr, ErrProcessUnverifiable)
			}
		}
	}
	after, nextUID, nextCredentials, nextState := independentLinuxWitness(pid, boot)
	if errors.Is(nextState, ErrProcessGone) {
		observed.ReadError = nextState
		return observed
	}
	if after.PID != pid || after.Birth != row.Birth || after.ParentPID != row.ParentPID || after.Group != row.Group ||
		nextUID != uid || nextCredentials != credentials {
		observed.ReadError = errors.Join(state, imageErr, nextState, ErrProcessUnverifiable)
		return observed
	}
	observed.UID = uid
	switch {
	case errors.Is(nextState, ErrProcessExited):
		observed.ReadError = nextState
	case errors.Is(state, ErrProcessNotExec) && (nextState == nil || errors.Is(nextState, ErrProcessNotExec)):
		observed.ReadError = state
	case state != nil || imageErr != nil || nextState != nil:
		observed.ReadError = errors.Join(state, imageErr, nextState)
	default:
		observed.Identity, observed.Argv0 = identity, argv0
	}
	return observed
}

func resolveIndependentExec(_ context.Context, row NativeProcess) (Identity, string, error) {
	return holdLinuxPreExec(row)
}

func resolveIndependentImage(row NativeProcess) (string, error) {
	boot, err := linuxBootTimeSeconds()
	if err != nil {
		return "", err
	}
	pid := row.Process.PID
	return linuxIndependentImage(row,
		func() (execproc.ProcessIdentity, int64, string, error) { return independentLinuxWitness(pid, boot) },
		func() (string, error) { return os.Readlink(fmt.Sprintf("/proc/%d/exe", pid)) },
		func(path string) error { _, err := os.Stat(path); return err })
}

func independentReadPlan(ctx context.Context) ([]execproc.ProcessIdentity, func(context.Context, execproc.ProcessIdentity) NativeProcess, error) {
	pids, err := linuxCensusPIDs()
	if err != nil {
		return nil, nil, censusListError(err)
	}
	boot, err := linuxBootTimeSeconds()
	if err != nil {
		return nil, nil, err
	}
	var seeds []NativeProcess
	for _, pid := range pids {
		if err = ctx.Err(); err != nil {
			return nil, nil, err
		}
		fields, readErr := linuxStatFields(pid)
		row := execproc.ProcessIdentity{PID: pid}
		if readErr == nil {
			row, readErr = linuxProcessIdentity(pid, fields, boot)
		}
		if readErr != nil {
			row.PID = pid
		}
		uid, _, ownerErr := independentLinuxCredentials(pid)
		seeds = append(seeds, NativeProcess{Process: row, UID: uid, ReadError: errors.Join(readErr, ownerErr)})
	}
	rows, read := independentCapturePlan(seeds, func(ctx context.Context, row execproc.ProcessIdentity) NativeProcess {
		return captureIndependentProcess(ctx, row, boot)
	})
	return rows, read, nil
}
