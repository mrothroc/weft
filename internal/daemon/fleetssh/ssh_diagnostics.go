package fleetssh

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// LaunchAdmissionMarker is emitted on stderr by the forced launcher before
// exec, so a first-exec denial can be reported in the correct phase.
const LaunchAdmissionMarker = "WEFT_FLEET_PHASE=launch_admission"

var errAdmissionTimeout = errors.New("launch admission budget expired")

type sshDiagnostics struct {
	mu          sync.Mutex
	stopStartup context.CancelCauseFunc
	budget      time.Duration
	timer       *time.Timer
	ended       bool
	admission   bool
	hostChanged bool
	keyRejected bool
	wrongMode   bool
	line        []byte
	discardLine bool
}

// Retain only fixed diagnostic facts and one bounded line in progress.
func (d *sshDiagnostics) Write(p []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, b := range p {
		switch {
		case b == '\n':
			if !d.discardLine {
				d.observe(strings.TrimSpace(string(d.line)))
			}
			d.line = d.line[:0]
			d.discardLine = false
		case len(d.line) == 2048:
			d.discardLine = true
		case !d.discardLine:
			d.line = append(d.line, b)
		}
	}
	return len(p), nil
}

func (d *sshDiagnostics) observe(line string) {
	switch {
	case line == LaunchAdmissionMarker && !d.admission:
		d.admission = true
		if d.ended {
			return
		}
		d.timer = time.AfterFunc(d.budget, func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if !d.ended {
				d.stopStartup(errAdmissionTimeout)
			}
		})
	case strings.Contains(line, "WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED!"),
		line == "Host key verification failed.":
		d.hostChanged = true
	case strings.HasSuffix(line, ": Permission denied (publickey)."):
		d.keyRejected = true
	case line == refusalCode(codeWrongMode).Error():
		d.wrongMode = true
	}
}

func (d *sshDiagnostics) endStartup() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.ended = true
	if d.timer != nil {
		d.timer.Stop()
	}
}

func (d *sshDiagnostics) startupFailure(ctx context.Context, sessionErr, waitErr error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if errors.Is(context.Cause(ctx), errAdmissionTimeout) {
		return admissionError(codePreflightTimeout)
	}
	var exit *exec.ExitError
	if !d.admission && errors.As(waitErr, &exit) && exit.ExitCode() == 255 {
		switch {
		case d.hostChanged:
			return refusalCode(codeHostPinMismatch)
		case d.keyRejected:
			return refusalCode(codeClientKeyRejected)
		}
	}
	if d.wrongMode {
		return refusalCode(codeWrongMode)
	}
	if d.admission {
		return admissionError(codePreflightFailed)
	}
	if errors.Is(sessionErr, io.EOF) {
		// OpenSSH reserves 255 for its own failures. Any other status, or a
		// clean exit, is the remote forced command's after authentication.
		if waitErr == nil {
			return peerUnavailable(0)
		}
		if errors.As(waitErr, &exit) && exit.ExitCode() != 255 {
			return peerUnavailable(exit.ExitCode())
		}
		return refusalCode(codeSSHFailed)
	}
	return sessionErr
}
