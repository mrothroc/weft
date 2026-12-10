//go:build unix

package worker

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

type admissionFailureProvisioner struct{}

func (admissionFailureProvisioner) Provision(context.Context, executor.ProvisionOpts) (*executor.Workspace, error) {
	return nil, errors.New("allocation refused before engine entry")
}
func (admissionFailureProvisioner) Cleanup(context.Context, *executor.Workspace) error { return nil }
func TestRunOnceProvisionFailureLogsAdmission(t *testing.T) {
	var log bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(previous)
	lease := terminalLease()
	lease.LeaseTimeout = 5 * time.Minute
	source := &poolEffectBackend{}
	engines := 0
	run := NewRunOnceExecutor(RunOnceConfig{Reporter: source, Provisioner: admissionFailureProvisioner{}, EngineFactory: func(string) (executor.RuntimeEngine, error) { engines++; return &wfMockEngine{}, nil }, Gates: workerAcceptingGateRunner{}})
	_, err := run.RunOnce(t.Context(), RunInput{Lease: *lease, Authority: source, NextSequence: 1, RenewalCadence: 30 * time.Second, ResultExpectation: "observational"})
	var provision *executor.WorkspaceProvisionError
	if !errors.As(err, &provision) || engines != 0 {
		t.Fatalf("provisioning error entered engine or lost classification: err=%v engines=%d", err, engines)
	}
	lines := strings.Split(log.String(), "\n")
	found := false
	for _, line := range lines {
		if strings.Contains(line, "msg=\"executing task\"") && strings.Contains(line, "task_id="+lease.TaskID) && strings.Contains(line, "engine="+lease.RequiredEngine) {
			found = true
		}
	}
	if !found {
		t.Fatalf("provisioning failure omitted admission diagnostic: %s", log.String())
	}
}
