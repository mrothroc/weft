//go:build darwin

package procidentity

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"os/exec"
	"strings"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"
	public "wefthq.dev/weft/core/plugin/daemonproto"
)

func darwinProcessHostSources(machine func(context.Context) (string, error), sysctl func(string) (string, error)) processHostSources {
	return processHostSources{
		machine: func(ctx context.Context) (string, error) {
			value, err := machine(ctx)
			if err == nil || ctx.Err() != nil {
				return value, err
			}
			reason := MachineIdentityOther
			// The ioreg adapter emits these two fixed messages.
			switch err.Error() {
			case "native machine identity unavailable":
				reason = MachineIdentityDarwinUnavailable
			case "invalid native machine identity":
				reason = MachineIdentityDarwinInvalid
			}
			return value, darwinMachineIdentityFailure(err, MachineIdentitySource{Path: darwinMachineIDSource, Reason: reason})
		},
		boot: func(ctx context.Context) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			raw, err := sysctl(darwinBootIDSource)
			if err != nil {
				source := MachineIdentitySource{Path: darwinBootIDSource, Reason: MachineIdentityOther}
				if errno, ok := err.(unix.Errno); ok && errno > 0 && errno <= 65535 &&
					machineIdentityErrnoText(source.Path, uint16(errno)) == errno.Error() {
					source.Reason, source.Errno = MachineIdentityDarwinSysctlErrno, uint16(errno)
				}
				return "", darwinMachineIdentityFailure(err, source)
			}
			raw = strings.TrimSpace(raw)
			id, err := uuid.Parse(raw)
			if err != nil || id == uuid.Nil || !strings.EqualFold(raw, id.String()) {
				source := MachineIdentitySource{Path: darwinBootIDSource, Reason: MachineIdentityDarwinInvalidBoot}
				return "", darwinMachineIdentityFailure(errors.New(source.causeText()), source)
			}
			return id.String(), nil
		},
		view:              func(context.Context) (string, error) { return "darwin-kernel-process-view", nil },
		derivationVersion: public.ProcessHostDerivationDarwinBootSessionUUID,
	}
}

// darwinMachineIdentity remembers IOPlatformUUID for this process. It is a
// property of the hardware or VM configuration and cannot change while the
// process runs, whereas reading it execs ioreg, which under heavy load can
// outlast the whole capture budget. The boot session and process view are
// still read on every capture.
var darwinMachineIdentity machineIdentityCache

func nativeProcessHostSources() processHostSources {
	sources := darwinProcessHostSources(func(ctx context.Context) (string, error) {
		raw, err := exec.CommandContext(ctx, "/usr/sbin/ioreg", "-a", "-r", "-d", "1", "-c", "IOPlatformExpertDevice").Output()
		if err != nil {
			if cause := ctx.Err(); cause != nil {
				return "", cause
			}
			return "", errors.New("native machine identity unavailable")
		}
		d := xml.NewDecoder(bytes.NewReader(raw))
		found := false
		for {
			token, err := d.Token()
			if err != nil {
				return "", errors.New("native machine identity unavailable")
			}
			start, ok := token.(xml.StartElement)
			if !ok {
				continue
			}
			if start.Name.Local == "key" {
				var key string
				if err := d.DecodeElement(&key, &start); err != nil {
					return "", err
				}
				found = key == darwinMachineIDSource
			} else if found && start.Name.Local == "string" {
				var value string
				if err := d.DecodeElement(&value, &start); err != nil {
					return "", err
				}
				id, err := uuid.Parse(value)
				if err != nil || id == uuid.Nil {
					return "", errors.New("invalid native machine identity")
				}
				return id.String(), nil
			}
		}
	}, func(name string) (string, error) { return unix.Sysctl(name) })
	sources.machine = darwinMachineIdentity.source(sources.machine)
	return sources
}

func darwinMachineIdentityFailure(err error, source MachineIdentitySource) error {
	return machineIdentityFailure{
		cause:      err,
		diagnostic: MachineIdentityDiagnostic{Sources: []MachineIdentitySource{source}},
	}
}
