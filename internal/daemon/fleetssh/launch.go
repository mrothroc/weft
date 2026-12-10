package fleetssh

import (
	"context"
	"errors"
	"io"
	"runtime"
	"time"

	"wefthq.dev/weft/core/execproc"
)

type SSHConfig struct {
	Executable, Host, User, ConfigFile, KnownHostsFile, IdentityFile string
	Port                                                             int
	LaunchAdmissionBudget                                            time.Duration
}

// ServeSSH dials the enrolled endpoint and serves its authenticated stdio
// channel. The remote command is selected exclusively by the SSH server.
func ServeSSH(ctx context.Context, cfg SSHConfig, enrollment Enrollment, authority Authority) error {
	return serveSSH(ctx, cfg, enrollment, authority, nil)
}

// ReconnectSSH keeps the same enrollment across SSH channels. Each channel
// independently registers with authority before it can report ready.
func ReconnectSSH(ctx context.Context, cfg SSHConfig, enrollment Enrollment, authority Authority, policy ReconnectPolicy) error {
	return Reconnect(ctx, enrollment, policy, func(ctx context.Context, current Enrollment, ready func()) error {
		return serveSSH(ctx, cfg, current, authority, ready)
	})
}

func serveSSH(ctx context.Context, cfg SSHConfig, enrollment Enrollment, authority Authority, ready func()) error {
	if !fleetOS(runtime.GOOS) || cfg.LaunchAdmissionBudget < 0 {
		return refusalCode(codeSSHConfig)
	}
	if authority == nil || !validEnrollment(enrollment) {
		return refusalCode(codeEnrollmentMismatch)
	}
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd, err := sshCommand(run, cfg)
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return refusalCode(codeSSHFailed)
	}
	defer func() { _ = stdout.Close() }()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return refusalCode(codeSSHFailed)
	}
	defer func() { _ = stdin.Close() }()

	startup, stopStartup := context.WithCancelCause(run)
	defer stopStartup(nil)
	diag := &sshDiagnostics{stopStartup: stopStartup, budget: admissionBudget(cfg.LaunchAdmissionBudget)}
	defer diag.endStartup()
	cmd.Stderr = diag
	cmd.WaitDelay = execproc.CLIWaitDelay
	execproc.ConfigureCommand(cmd)
	if err := execproc.StartObserved(run, cmd); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return refusalCode(codeSSHFailed)
	}

	initialized := false
	sessionErr := serveSession(run, newFrames(stdout, stdin), enrollment, authority, startup, func() error {
		diag.endStartup()
		if err := startup.Err(); err != nil {
			return err
		}
		initialized = true
		return nil
	}, ready)
	diag.endStartup()
	// Let SSH deliver any final refusal and reap normally. An unresponsive
	// subprocess is canceled through the shared execproc process-group owner.
	_ = stdin.Close()
	joinTimer := time.AfterFunc(execproc.CLIWaitDelay, cancel)
	defer joinTimer.Stop()
	waitErr := execproc.WaitObserved(run, cmd)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if isDefinitive(errorCode(sessionErr)) {
		return sessionErr
	}
	if !initialized {
		return diag.startupFailure(startup, sessionErr, waitErr)
	}
	if errors.Is(sessionErr, io.EOF) && waitErr != nil {
		return refusalCode(codeSSHFailed)
	}
	return sessionErr
}
