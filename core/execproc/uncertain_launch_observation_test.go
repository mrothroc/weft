//go:build darwin || linux

package execproc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"testing"
	"time"
)

type launchFailureObserver struct {
	startedErr, finishedErr error
	evidence                ProcessEvidence
	finished                int
	mutate                  bool
}

func (*launchFailureObserver) BeforeStart(context.Context, string) error        { return nil }
func (o *launchFailureObserver) Started(context.Context, ProcessIdentity) error { return o.startedErr }
func (o *launchFailureObserver) Finished(_ context.Context, e ProcessEvidence) error {
	o.evidence = e
	o.finished++
	if o.mutate && len(e.Owned) > 0 {
		e.Owned[0].Birth = "changed by callback"
	}
	return o.finishedErr
}

type launchTestCause struct{ name string }

func (e *launchTestCause) Error() string { return e.name }

func TestUncertainLaunchReturnsProcessObservation(t *testing.T) {
	for _, stage := range []string{"capture", "identity_birth", "identity_pid", "identity_group", "identity_foreign_pid", "started"} {
		for _, cause := range []error{context.Canceled, context.DeadlineExceeded, errors.New("429 overloaded")} {
			t.Run(fmt.Sprintf("%s/%v", stage, cause), func(t *testing.T) {
				observer := &launchFailureObserver{}
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "printf r; exec sleep 30")
				ConfigureCommand(cmd)
				stdout, err := cmd.StdoutPipe()
				if err != nil {
					t.Fatal(err)
				}
				probe := uncertainLaunchProbe{capture: func(_ context.Context, pid int) (ProcessIdentity, error) {
					var ready [1]byte
					if _, err := io.ReadFull(stdout, ready[:]); err != nil {
						return ProcessIdentity{}, err
					}
					id := ProcessIdentity{PID: pid, Group: pid, Birth: "fixture"}
					switch stage {
					case "capture":
						return id, cause
					case "identity_birth":
						id.Birth = ""
					case "identity_pid":
						id.PID, id.Group = 1, 1
					case "identity_group":
						id.Group = 1
					case "identity_foreign_pid":
						id.PID, id.Group = pid+1, pid+1
					case "started":
						observer.startedErr = cause
					}
					return id, nil
				}, census: func(context.Context) ([]ProcessIdentity, error) { return nil, nil }}
				ctx = WithProcessIdentityProbe(WithProcessObserver(ctx, observer), probe)
				err = StartObserved(ctx, cmd)
				var observation *ProcessObservationError
				if !errors.As(err, &observation) {
					t.Errorf("post-start failure is not a process observation: %v", err)
				}
				if !strings.HasPrefix(stage, "identity_") && !errors.Is(err, cause) {
					t.Errorf("original cause missing: %v", err)
				}
				if observer.finished != 1 || !observer.evidence.Joined || observer.evidence.DrainKnown || observer.evidence.NotStarted || cmd.ProcessState == nil {
					t.Errorf("uncertain evidence: %+v", observer)
				}
				if _, present := observedCommands.Load(cmd); present {
					t.Error("failed launch left a second wait obligation")
				}
			})
		}
	}
}

func TestUncertainLaunchJoinedCauses(t *testing.T) {
	original := &launchTestCause{"original"}
	stop := errors.New("stop cause")
	signal := errors.New("signal cause")
	census := &CensusSnapshotUnavailableError{Err: io.ErrUnexpectedEOF}
	finished := errors.New("finished cause")
	observer := &launchFailureObserver{finishedErr: finished}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "exit 0")
	ConfigureCommand(cmd)
	originalCancel := cmd.Cancel
	cmd.Cancel = func() error { return errors.Join(originalCancel(), stop) }
	probe := uncertainLaunchProbe{capture: func(context.Context, int) (ProcessIdentity, error) { return ProcessIdentity{}, original }, census: func(context.Context) ([]ProcessIdentity, error) { return nil, census }}
	ctx = WithProcessIdentityProbe(WithProcessObserver(ctx, observer), probe)
	err := startObserved(ctx, cmd, func(cmd *exec.Cmd) (bool, error) {
		owned, e := killStartedGroup(cmd)
		return owned, errors.Join(e, signal)
	})
	var observation *ProcessObservationError
	if !errors.As(err, &observation) {
		t.Errorf("missing observation: %v", err)
	}
	for _, cause := range []error{original, stop, signal, census, finished} {
		if !errors.Is(err, cause) {
			t.Errorf("lost joined cause %v: %v", cause, err)
		}
	}
	var typed *launchTestCause
	var snapshot *CensusSnapshotUnavailableError
	if !errors.As(err, &typed) || typed != original || !errors.As(err, &snapshot) || snapshot != census {
		t.Error("typed joined causes lost")
	}
	if !strings.Contains(err.Error(), "launch identity uncertain") {
		t.Errorf("cleanup evidence reason lost: %v", err)
	}
}

func TestUncertainLaunchEvidenceSnapshot(t *testing.T) {
	observer := &launchFailureObserver{mutate: true}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "exit 0")
	ConfigureCommand(cmd)
	cause := errors.New("capture incomplete")
	probe := uncertainLaunchProbe{capture: func(_ context.Context, pid int) (ProcessIdentity, error) {
		return ProcessIdentity{PID: pid, Group: pid, Birth: "leader"}, cause
	}, census: func(context.Context) ([]ProcessIdentity, error) {
		return []ProcessIdentity{{PID: cmd.Process.Pid, Group: cmd.Process.Pid, Birth: "leader", Zombie: true}}, nil
	}}
	ctx = WithProcessIdentityProbe(WithProcessObserver(ctx, observer), probe)
	err := StartObserved(ctx, cmd)
	var observation *ProcessObservationError
	if !errors.As(err, &observation) || observation.Evidence == nil {
		t.Fatal("missing local cleanup evidence", err)
	}
	e := observation.Evidence
	if e.Nonce == "" || e.Leader.Birth != "leader" || !e.Joined || e.DrainKnown || e.NotStarted || !strings.HasPrefix(e.Reason, "launch identity uncertain") || len(e.Owned) != 1 || e.Owned[0].Birth != "leader" {
		t.Fatalf("aliased/incomplete evidence: %+v", e)
	}
	observer.evidence.Owned[0].Birth = "mutated after return"
	if e.Owned[0].Birth != "leader" {
		t.Fatal("returned evidence aliases observer")
	}
	if !errors.Is(err, cause) {
		t.Fatal("snapshot replaced original cause")
	}
}
func TestUncertainLaunchEvidenceNotSerialized(t *testing.T) {
	err := &ProcessObservationError{Reason: "PROCESS_DRAIN_UNCONFIRMED", Err: errors.New("fixture"), Evidence: &ProcessEvidence{Nonce: "local-only-evidence"}}
	raw, e := json.Marshal(err)
	if e != nil {
		t.Fatal(e)
	}
	if strings.Contains(string(raw), "vidence") || strings.Contains(string(raw), "local-only-evidence") {
		t.Fatalf("local snapshot leaked into JSON: %s", raw)
	}
}
