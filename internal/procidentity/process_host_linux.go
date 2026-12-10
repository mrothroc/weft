//go:build linux

package procidentity

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

func linuxProcessHostSources(machine func(context.Context) (string, error), readFile func(string) ([]byte, error), readLink func(string) (string, error), pid int) processHostSources {
	return processHostSources{machine: machine, boot: func(context.Context) (string, error) {
		raw, err := readFile("/proc/sys/kernel/random/boot_id")
		if err != nil {
			return "", err
		}
		id, err := uuid.Parse(strings.TrimSpace(string(raw)))
		if err != nil || id == uuid.Nil {
			return "", errors.New("invalid native boot identity")
		}
		return id.String(), nil
	}, view: func(ctx context.Context) (string, error) {
		self, err := readLink("/proc/self/ns/pid")
		if err != nil {
			return "", err
		}
		init, initErr := readLink("/proc/1/ns/pid")
		if initErr != nil && !errors.Is(initErr, os.ErrPermission) {
			return "", initErr
		}
		if (initErr == nil && self != init) || !strings.HasPrefix(self, "pid:[") || !strings.HasSuffix(self, "]") {
			return "", errors.Join(errors.New("mixed native census namespace"), initErr)
		}
		inode, err := strconv.ParseUint(strings.TrimSuffix(strings.TrimPrefix(self, "pid:["), "]"), 10, 64)
		if err != nil || inode == 0 {
			return "", errors.Join(errors.New("invalid native census namespace"), initErr)
		}
		if initErr != nil {
			if err := proveLinuxProcessView(ctx, readFile, pid); err != nil {
				return "", fmt.Errorf("%w: cannot prove native census namespace: %w", initErr, err)
			}
		}
		return self, nil
	}}
}

func proveLinuxProcessView(ctx context.Context, readFile func(string) ([]byte, error), pid int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	mounts, err := readFile("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	if !procViewCompleteWithMountCheck(mounts, linuxProcessHostAllowsMount) {
		return errors.New("unproven native proc mount view")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	status, err := readFile("/proc/self/status")
	if err != nil {
		return err
	}
	if !linuxProcessHostStatusMatches(status, pid) {
		return errors.New("mixed or unverifiable native census namespace")
	}
	return ctx.Err()
}

func linuxProcessHostAllowsMount(mountpoint string) bool {
	entry, tail, _ := strings.Cut(strings.TrimPrefix(mountpoint, "/proc/"), "/")
	switch entry {
	case "stat":
		return tail != ""
	case "sys":
		const bootIDPath = "kernel/random/boot_id"
		return tail != "" && tail != bootIDPath && !strings.HasPrefix(bootIDPath, tail+"/")
	}
	if entry != "self" && !mountInfoNumber(entry, true) {
		return true
	}
	switch tail {
	case "", "stat", "status", "cmdline", "exe", "mountinfo", "ns", "ns/pid":
		return false
	default:
		return true
	}
}

func linuxProcessHostStatusMatches(status []byte, pid int) bool {
	var tgid, nstgid uint64
	for line := range strings.SplitSeq(string(status), "\n") {
		key, value, _ := strings.Cut(line, ":")
		var field *uint64
		switch key {
		case "Tgid":
			field = &tgid
		case "NStgid":
			// The vector starts at the proc mount's namespace and ends at
			// our active namespace. Even equal IDs at two levels mean a mismatch.
			field = &nstgid
		default:
			continue
		}
		values := strings.Fields(value)
		if *field != 0 || len(values) != 1 {
			return false
		}
		number, err := strconv.ParseUint(values[0], 10, 64)
		if err != nil || number == 0 {
			return false
		}
		*field = number
	}
	return pid > 0 && tgid == uint64(pid) && nstgid == uint64(pid)
}

func nativeProcessHostSources() processHostSources {
	machine := func(ctx context.Context) (string, error) {
		return linuxMachineIdentity(ctx, openLinuxMachineIDFile, 0)
	}
	return linuxProcessHostSources(machine, os.ReadFile, os.Readlink, os.Getpid())
}
