package maintenance

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/procidentity"
)

// The subprocess is this test binary, never a product command or engine.
func TestM0CohortChildProcess(t *testing.T) {
	directory := os.Getenv("COHORT_TEST_DIRECTORY")
	if directory == "" {
		t.Skip("subprocess only")
	}
	registry, err := NewRegistry(directory)
	if err != nil {
		t.Fatal(err)
	}
	var intent Intent
	if err = json.Unmarshal([]byte(os.Getenv("COHORT_TEST_INTENT")), &intent); err != nil {
		t.Fatal(err)
	}
	if mode := os.Getenv("COHORT_TEST_ACTIVITY"); mode != "" {
		lease, err := registry.Enroll(t.Context(), intent.Interests[0], "live-call", false, "")
		if err != nil {
			t.Fatal(err)
		}
		release, err := lease.Enter(t.Context(), intent.Interests[0])
		if err != nil {
			t.Fatal(err)
		}
		if mode == "closing" {
			if err = lease.CloseIntake(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		ready := struct {
			Record cohortRecord
			Count  uint64
		}{lease.record, activityCount(t, lease)}
		if err = json.NewEncoder(os.Stdout).Encode(ready); err != nil {
			t.Fatal(err)
		}
		command, err := bufio.NewReader(os.Stdin).ReadByte()
		if err != nil {
			t.Fatal(err)
		}
		if command == 'x' {
			os.Exit(23)
		}
		if err = release(); err != nil {
			t.Fatal(err)
		}
		if err = lease.finishJoined(t.Context()); err != nil {
			t.Fatal(err)
		}
		return
	}
	if os.Getenv("COHORT_TEST_PARENT") == "unregistered" {
		if _, err = fmt.Fprintln(os.Stdout, "unregistered"); err != nil {
			t.Fatal(err)
		}
		if _, err = bufio.NewReader(os.Stdin).ReadByte(); err != nil {
			t.Fatal(err)
		}
		return
	}
	if parent := os.Getenv("COHORT_TEST_PARENT"); parent != "" {
		lease, err := registry.Enroll(t.Context(), intent.Interests[0], "child", false, parent)
		if err != nil {
			t.Fatal(err)
		}
		if err = json.NewEncoder(os.Stdout).Encode(lease.record); err != nil {
			t.Fatal(err)
		}
		if _, err = bufio.NewReader(os.Stdin).ReadByte(); err != nil {
			t.Fatal(err)
		}
		if err = lease.CloseIntake(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err = lease.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		return
	}
	lock, err := registry.Acquire(t.Context(), intent)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	if _, err = fmt.Fprintln(os.Stdout, "locked"); err != nil {
		t.Fatal(err)
	}
	if _, err = bufio.NewReader(os.Stdin).ReadByte(); err != nil {
		t.Fatal(err)
	}
}

func activityChild(t *testing.T, r *Registry, intent Intent, mode string) (cohortRecord, uint64, func(byte) error) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(intent)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestM0CohortChildProcess$")
	cmd.Env = append(os.Environ(), "COHORT_TEST_DIRECTORY="+r.directory, "COHORT_TEST_INTENT="+string(body), "COHORT_TEST_ACTIVITY="+mode)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	var waitErr error
	finish := func(command byte) error {
		once.Do(func() {
			_, writeErr := in.Write([]byte{command})
			closeErr := in.Close()
			waitErr = errors.Join(writeErr, closeErr, cmd.Wait())
			cancel()
		})
		return waitErr
	}
	t.Cleanup(func() { _ = finish('x'); cancel(); _ = out.Close() })
	var ready struct {
		Record cohortRecord
		Count  uint64
	}
	if err = json.NewDecoder(out).Decode(&ready); err != nil {
		t.Fatal(err)
	}
	return ready.Record, ready.Count, finish
}

func TestM0CoordinatorSeesLiveLocalToolCrossProcess(t *testing.T) {
	r, _, intent := cohortFixture(t)
	record, count, finish := activityChild(t, r, intent, "live")
	if count != 1 {
		t.Errorf("child announced local count=%d, want 1", count)
	}
	again, err := NewRegistry(r.directory)
	if err != nil {
		t.Fatal(err)
	}
	stored := costIndex(t, again).Cohorts[record.ID]
	if stored.InFlight != 0 || stored.Finished {
		t.Error("child did not retain unfinished zero-count evidence")
	}
	lock := publishCohortIntent(t, again, intent)
	requireCohortRefusal(t, lock.CheckQuiescent(t.Context(), Census{Complete: true}))
	if err = finish('d'); err != nil {
		t.Fatal(err)
	}
	if err = lock.CheckQuiescent(t.Context(), Census{Complete: true}); err != nil {
		t.Fatal(err)
	}
}

func TestM0LiveToolCrashRetainsUnfinishedEvidence(t *testing.T) {
	for _, mode := range []string{"live", "closing"} {
		t.Run(mode, func(t *testing.T) {
			r, _, intent := cohortFixture(t)
			record, count, finish := activityChild(t, r, intent, mode)
			if count != 1 {
				t.Errorf("crash child announced local count=%d, want 1", count)
			}
			probe := procidentity.ExecutionProbe{}
			identity, err := probe.Capture(t.Context(), record.PID)
			if err != nil {
				t.Fatal(err)
			}
			lock := publishCohortIntent(t, r, intent)
			requireCohortRefusal(t, lock.CheckQuiescent(t.Context(), Census{Complete: true}))
			var exit *exec.ExitError
			if err = finish('x'); !errors.As(err, &exit) || exit.ExitCode() != 23 {
				t.Fatalf("unexpected abrupt exit: %v", err)
			}
			again, err := NewRegistry(r.directory)
			if err != nil {
				t.Fatal(err)
			}
			stored, ok := costIndex(t, again).Cohorts[record.ID]
			if !ok || stored.Finished || stored.Nonce != record.Nonce || !stored.Identity.Matches(record.Identity) || stored.InFlight != 0 {
				t.Fatalf("crash lost unfinished identity: found=%v record=%+v", ok, stored)
			}
			requireCohortRefusal(t, lock.CheckQuiescent(t.Context(), Census{Complete: true}))
			rows, censusErr := probe.Census(execproc.WithProcessCensusScope(t.Context(), execproc.ProcessCensusScope{Leader: identity}))
			census := Census{Complete: censusErr == nil}
			if censusErr != nil {
				census.Unknown = []string{"native census unavailable"}
			} else {
				for _, row := range rows {
					if row.PID == identity.PID {
						census.Unknown = []string{"leader identity remains"}
					}
				}
			}
			requireCohortRefusal(t, lock.CheckQuiescent(t.Context(), census))
		})
	}
}

func cohortChild(t *testing.T, r *Registry, intent Intent, parent string) (*exec.Cmd, *bufio.Reader) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(intent)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestM0CohortChildProcess$")
	cmd.Env = append(os.Environ(), "COHORT_TEST_DIRECTORY="+r.directory, "COHORT_TEST_INTENT="+string(body), "COHORT_TEST_PARENT="+parent)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		defer cancel()
		_, writeErr := in.Write([]byte{1})
		closeErr := in.Close()
		waitErr := cmd.Wait()
		if err := errors.Join(writeErr, closeErr, waitErr); err != nil {
			t.Error(err)
		}
	})
	return cmd, bufio.NewReader(out)
}
func TestM0OrderedCoordinatorLocksCrossProcess(t *testing.T) {
	r, interest, intent := cohortFixture(t)
	second := Interest{Root: t.TempDir(), Sources: []string{"second-source"}}
	intent.Interests = []Interest{second, interest}
	_, reader := cohortChild(t, r, intent, "")
	if line, err := reader.ReadString('\n'); err != nil || line != "locked\n" {
		t.Fatalf("lock barrier: %q %v", line, err)
	}
	intent.Interests = []Interest{interest, second}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	lock, err := r.Acquire(ctx, intent)
	if lock != nil {
		_ = lock.Close()
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("competing coordinator escaped held locks: %v", err)
	}
}
func TestM0PendingHandoffRequiresLiveBirth(t *testing.T) {
	r, interest, intent := cohortFixture(t)
	parent, err := r.Enroll(t.Context(), interest, "starter", true, "")
	if err != nil {
		t.Fatal(err)
	}
	child, reader := cohortChild(t, r, intent, parent.record.ID)
	var record cohortRecord
	if err = json.NewDecoder(reader).Decode(&record); err != nil {
		t.Fatal(err)
	}
	live, err := procidentity.Probe(child.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if record.PID != child.Process.Pid || !record.Identity.Matches(live) || record.Nonce == parent.record.Nonce {
		t.Fatal("child enrollment is not bound to its own real birth and nonce")
	}
	if err = r.update(t.Context(), func(index *cohortIndex) error {
		bad := record
		bad.Interests = []Interest{{Root: t.TempDir(), Sources: []string{"unrelated"}}}
		index.Cohorts[record.ID] = bad
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	requireCohortRefusal(t, parent.HandOff(t.Context(), record.ID))
	if err = r.update(t.Context(), func(index *cohortIndex) error {
		bad := record
		bad.Identity.StartedAt = bad.Identity.StartedAt.Add(-time.Hour)
		index.Cohorts[record.ID] = bad
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	requireCohortRefusal(t, parent.HandOff(t.Context(), record.ID))
	if err = r.update(t.Context(), func(index *cohortIndex) error { index.Cohorts[record.ID] = record; return nil }); err != nil {
		t.Fatal(err)
	}
	if err = parent.HandOff(t.Context(), record.ID); err != nil {
		t.Fatal(err)
	}
}
func TestM0EnrollmentLockReleasedBeforeEffects(t *testing.T) {
	r, interest, intent := cohortFixture(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	completed := make(chan error, 1)
	go func() {
		completed <- r.WithStart(t.Context(), interest, "request", func(context.Context) error { close(entered); <-release; return nil })
	}()
	<-entered
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	lock, err := r.Acquire(ctx, intent)
	if err != nil {
		close(release)
		t.Fatal(err)
	}
	publishErr := lock.Publish(ctx)
	_ = lock.Close()
	close(release)
	effectErr := <-completed
	if err = errors.Join(publishErr, effectErr); err != nil {
		t.Fatal("enrollment mutex extended into effect lifetime", err)
	}
}

func TestM0NativeCensusCannotClearUnregisteredChild(t *testing.T) {
	registry, _, intent := cohortFixture(t)
	lock := publishCohortIntent(t, registry, intent)
	child, reader := cohortChild(t, registry, intent, "unregistered")
	if line, err := reader.ReadString('\n'); err != nil || line != "unregistered\n" {
		t.Fatalf("child start barrier: %q %v", line, err)
	}
	if err := registry.update(t.Context(), func(index *cohortIndex) error {
		if len(index.Cohorts) != 0 {
			t.Error("unregistered witness unexpectedly enrolled")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	probe := procidentity.ExecutionProbe{}
	identity, err := probe.Capture(ctx, child.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	rows, censusErr := probe.Census(execproc.WithProcessCensusScope(ctx, execproc.ProcessCensusScope{Leader: identity}))
	census := Census{Complete: censusErr == nil}
	if censusErr != nil {
		census.Unknown = []string{censusErr.Error()}
		t.Log("native census unavailable; readiness must refuse", censusErr)
	} else {
		found := false
		for _, row := range rows {
			if row.PID == identity.PID && row.Birth == identity.Birth {
				found = true
				break
			}
		}
		if !found {
			t.Fatal("complete native census omitted the held child")
		}
		// No enrolled source interest can classify this real process as foreign.
		census.Unknown = []string{"unregistered process birth"}
	}
	requireCohortRefusal(t, lock.CheckQuiescent(t.Context(), census))
}
