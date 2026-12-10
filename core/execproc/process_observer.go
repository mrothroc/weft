package execproc

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"
)

// ProcessIdentity records an OS birth identity, never just a reusable PID.
type ProcessIdentity struct {
	PID       int    `json:"pid"`
	ParentPID int    `json:"parent_pid"`
	Group     int    `json:"group"`
	Birth     string `json:"birth"`
	Nonce     string `json:"nonce"`
	Zombie    bool   `json:"zombie"`
}

// ProcessEvidence is a scoped independent census after the direct child joins.
// DrainKnown covers the observed process group and captured descendants. An
// identity conflict, unresolved census failure or unknown launch refuses drain.
// A classified whole-table outage can be superseded only by post-join proof.
// An escape detached and reparented before observation (including during a
// sampling outage) is outside this scope.
type ProcessEvidence struct {
	Nonce  string          `json:"nonce"`
	Leader ProcessIdentity `json:"leader"`
	// Owned is the residual roster: the captured leader anchor plus descendants
	// not yet proven absent by a complete census, including retained zombies.
	// It is not a lifetime genealogy or a drain verdict; use DrainKnown/Reason.
	Owned      []ProcessIdentity `json:"owned"`
	Joined     bool              `json:"joined"`
	NotStarted bool              `json:"not_started"`
	DrainKnown bool              `json:"drain_known"`
	Reason     string            `json:"reason,omitempty"`

	InitialSample  *InitialSampleDiagnostic `json:"initial_sample,omitempty"`
	PostJoinSample *CensusSampleDiagnostic  `json:"post_join_sample,omitempty"`
}

// StartFailureError records a failed cmd.Start after acknowledged registration
// and completion. Evidence is a diagnostic copy; Proof returns the frozen facts.
type StartFailureError struct {
	Err      error
	Evidence *ProcessEvidence
	proof    *ProcessEvidence
}

func (e *StartFailureError) Error() string { return e.Err.Error() }
func (e *StartFailureError) Unwrap() error { return e.Err }

// Proof exposes a fresh copy only for failures minted at the launch boundary.
// Merely constructing the exported diagnostic type does not create proof.
func (e *StartFailureError) Proof() *ProcessEvidence {
	if e == nil || e.proof == nil {
		return nil
	}
	return copyProcessEvidence(*e.proof)
}

// ProcessObserver is an explicit execution capability. It runs at launch/join,
// NEVER on lease renewal. BeforeStart must durably record the launch gap.
type ProcessObserver interface {
	BeforeStart(context.Context, string) error
	Started(context.Context, ProcessIdentity) error
	Finished(context.Context, ProcessEvidence) error
}

// ProcessIdentityProbe is supplied by the host. Core interprets evidence but
// never reads OS identity. Capture must resolve first-exec uncertainty; Census
// returns complete coherent birth/topology evidence covering the supplied
// ProcessCensusScope, or an error (never presumed death). A successful census
// may omit a scoped PID only with proof of absence, never unreadability.
// Capture may accept an executed, exited owned leader with coherent topology;
// its group must still be censused after join before claiming drain. Census
// must be safe for concurrent calls: a call abandoned at its deadline may still
// be running when the next one starts.
type ProcessIdentityProbe interface {
	Capture(context.Context, int) (ProcessIdentity, error)
	Census(context.Context) ([]ProcessIdentity, error)
}

// ProcessIdentitySignaller optionally stops one exact process instance. The host
// must bind the signal to that instance in the kernel, never check then kill a
// reusable PID or group. An error (including absence) is not a drain receipt.
// Implementations check ctx before signalling; callers also bound callback waits.
type ProcessIdentitySignaller interface {
	SignalOwned(context.Context, ProcessIdentity) error
}

// ProcessIdentityAbsenceProbe is an optional host capability that proves a
// single exact process instance is gone without a full census. Only a definitive
// no-such-process result may report absence: an unreaped zombie still holds its
// PID, a reused PID is present, and an error is never absence. Absence proves
// only that the leader was reaped; it never proves descendant drain. Calls are
// cheap, respect ctx, and never presume death from a read failure.
type ProcessIdentityAbsenceProbe interface {
	Absent(context.Context, ProcessIdentity) (bool, error)
}

type probeKey struct{}

func WithProcessIdentityProbe(ctx context.Context, probe ProcessIdentityProbe) context.Context {
	return context.WithValue(ctx, probeKey{}, probe)
}
func HasProcessIdentityProbe(ctx context.Context) bool {
	probe, ok := ctx.Value(probeKey{}).(ProcessIdentityProbe)
	return ok && probe != nil
}

type observerKey struct{}

func WithProcessObserver(ctx context.Context, observer ProcessObserver) context.Context {
	return context.WithValue(ctx, observerKey{}, observer)
}
func HasProcessObserver(ctx context.Context) bool {
	_, ok := ctx.Value(observerKey{}).(ProcessObserver)
	return ok
}

type observedCommand struct {
	command      *exec.Cmd // map key only; never read Cmd fields concurrently with Wait
	observer     ProcessObserver
	collector    ProcessEvidenceCollector
	probe        ProcessIdentityProbe
	nonce        string
	leader       ProcessIdentity
	mu           sync.Mutex
	owned        map[int]ProcessIdentity
	unknown      bool
	outages      uint64
	issues       map[string]processIssue
	pinnedLeader bool
	joining      bool
	stop         context.CancelFunc
	reapStop     chan struct{}
	done         chan struct{}
	fastUntil    time.Time
	now          func() time.Time

	initialSample *initialSampleTrace
}

var observedCommands sync.Map

// StartObserved preserves cmd.Start when no observer is supplied. Failure to
// persist a started identity kills/reaps the owned group and leaves recovery.
// WaitObserved is required to persist final evidence. A complete census proving
// the leader PID absent also stops polling and releases an unclaimed command;
// after the observation context ends, an optional single-PID absence probe
// reclaims an unclaimed entry once a later bare Wait has reaped the leader.
// Like raw/unobserved waiting, this emits no Finished callback or Joined receipt,
// claims no drain, and resolves no recovery latch. An unreaped zombie still
// holds its PID, so its entry remains until WaitObserved consumes it.
func StartObserved(ctx context.Context, cmd *exec.Cmd) error {
	if err := prepareTermination(cmd); err != nil {
		terminationCommands.Delete(cmd)
		return err
	}
	err := startObserved(ctx, cmd, killStartedGroup)
	if err != nil {
		terminationCommands.Delete(cmd)
	}
	return collectProcessFailure(ctx, err)
}

// processCleanupBudget bounds every post-join and uncertain-launch cleanup
// census, independent of a host probe's context cooperation.
const processCleanupBudget = 2 * time.Second

// processEvidenceBudget bounds durable process-evidence persistence (the
// Finished record). It is deliberately separate from processCleanupBudget: a
// census is a bounded host probe read, while the Finished record is a store
// write that can queue behind unrelated accepted writes, such as workspace
// activity records. The ad hoc runner serializes both through one effect gate
// and one SQLite writer, and it bounds each activity write by the terminal
// drain budget. Binding the record to the shorter census budget made a
// progressing write lose that race and report a missing persist for a drain
// that was already proven. The census budget stays 2s; only the record gets
// this terminal-drain-sized allowance, and a persist that still exceeds it
// remains a failure.
const processEvidenceBudget = 5 * time.Second

// launchProofBudget bounds each step of proving a child that has already
// started: the identity capture, and separately the Started record. For the
// capture it matches the host probe's own bound. Started previously ran on the
// run's context, unbounded for a live run; it now gets this bound of its own,
// the same terminal-drain-sized allowance as the Finished record's
// processEvidenceBudget. The bound only limits a probe or observer that honours
// its context.
const launchProofBudget = 5 * time.Second

// proveLaunch captures the identity of a child that cmd.Start has already
// started and records it as Started. The child exists from here on, and proving
// it is bookkeeping, not launch authority, so both steps run on bounded,
// cancellation-independent contexts, like launch registration and cleanup. A
// cancel or deadline landing between cmd.Start and the capture (likely under
// load, when the child can report readiness first) must not turn an owned,
// started child into an uncertain launch that can never claim drain. The
// durable observer still applies its own authority checks to Started.
func proveLaunch(ctx context.Context, cmd *exec.Cmd, probe ProcessIdentityProbe, observer observationSink, nonce string) (ProcessIdentity, error) {
	capture, finishCapture := context.WithTimeout(context.WithoutCancel(ctx), launchProofBudget)
	defer finishCapture()
	id, err := probe.Capture(capture, cmd.Process.Pid)
	if err != nil {
		return id, err
	}
	id.Nonce = nonce
	if id.Group != id.PID || id.PID <= 1 || id.PID != cmd.Process.Pid || id.Birth == "" {
		return id, errors.New("observed command requires an owned process group")
	}
	started, finishStarted := context.WithTimeout(context.WithoutCancel(ctx), launchProofBudget)
	defer finishStarted()
	return id, observer.started(started, id)
}

// newLaunchNonce returns a random RFC 4122 version 4 identifier, the same
// shape persisted launch evidence has always used.
func newLaunchNonce() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// RecordNotStarted records a refused launch when the caller knows it never
// attempted to start a process. It preserves the refusal even if recording fails.
func RecordNotStarted(ctx context.Context, cause error) error {
	observer, ok := processObservationSink(ctx)
	if !ok {
		return cause
	}
	nonce, err := registerObservedLaunch(ctx, observer)
	if err != nil {
		return errors.Join(cause, err)
	}
	return collectProcessFailure(ctx, finishNotStarted(ctx, observer, nonce, cause))
}

func registerObservedLaunch(ctx context.Context, observer observationSink) (string, error) {
	nonce, err := newLaunchNonce()
	if err != nil {
		return "", fmt.Errorf("process launch nonce: %w", err)
	}
	if err := observer.registerLaunch(ctx, nonce); err != nil {
		return "", fmt.Errorf("process launch evidence: %w", err)
	}
	return nonce, nil
}

func finishNotStarted(ctx context.Context, observer observationSink, nonce string, cause error) error {
	evidenceCtx, finish := context.WithTimeout(context.WithoutCancel(ctx), processEvidenceBudget)
	defer finish()
	evidence := ProcessEvidence{Nonce: nonce, NotStarted: true, DrainKnown: true}
	if err := observer.finished(withProcessFinishFacts(evidenceCtx, ProcessFinishFacts{Uncertainty: "none"}), evidence); err != nil {
		return errors.Join(cause, err)
	}
	return &StartFailureError{Err: cause, Evidence: copyProcessEvidence(evidence), proof: copyProcessEvidence(evidence)}
}

func startObserved(ctx context.Context, cmd *exec.Cmd, killGroup func(*exec.Cmd) (bool, error)) error {
	observer, ok := processObservationSink(ctx)
	if !ok {
		return cmd.Start()
	}
	probe, ok := ctx.Value(probeKey{}).(ProcessIdentityProbe)
	if !ok || probe == nil {
		return errors.New("observed execution requires a process identity probe")
	}
	nonce, err := registerObservedLaunch(ctx, observer)
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return finishNotStarted(ctx, observer, nonce, err)
	}
	launched := time.Now()
	if provider, ok := probe.(processCensusProvider); ok {
		launched = provider.ProcessCensusSampler().clock.Now()
	}
	id, err := proveLaunch(ctx, cmd, probe, observer, nonce)
	if err != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), processCleanupBudget)
		defer cancel()
		evidence, facts, stopErr := stopUncertainLaunchFacts(cleanup, cmd, probe, nonce, id, killGroup)
		evidenceCtx, finish := context.WithTimeout(context.WithoutCancel(ctx), processEvidenceBudget)
		defer finish()
		snapshot := copyProcessEvidence(evidence)
		finishedErr := observer.finished(withProcessFinishFacts(evidenceCtx, facts), evidence)
		return &ProcessObservationError{Reason: "PROCESS_DRAIN_UNCONFIRMED", Evidence: snapshot, InitialSample: snapshot.InitialSample, Err: errors.Join(err, stopErr, finishedErr, errors.New(snapshot.Reason))}
	}
	observeCtx, stopObserve := context.WithCancel(ctx)
	reapStop := make(chan struct{})
	var stopOnce sync.Once
	stop := func() {
		stopObserve()
		stopOnce.Do(func() { close(reapStop) })
	}
	tracked := &observedCommand{observer: observer.durable, collector: observer.local, probe: probe, nonce: nonce, leader: id, owned: map[int]ProcessIdentity{id.PID: id}, stop: stop, reapStop: reapStop, done: make(chan struct{}), pinnedLeader: true}
	tracked.fastUntil = launched.Add(time.Second)
	tracked.now = time.Now
	if provider, ok := probe.(processCensusProvider); ok {
		tracked.now = provider.ProcessCensusSampler().clock.Now
	}
	// Capture group survivors before returning an already-exited leader to a
	// caller that can immediately reap it. This sample is bounded independently
	// of a probe's cooperation, just like post-join cleanup.
	initial, finishInitial := context.WithTimeout(observeCtx, processCleanupBudget)
	initial, trace := sampleTraceContext(initial, probe)
	_, sampleErr := tracked.sample(initial)
	trace.finish(initial)
	if sampleErr != nil && observeCtx.Err() == nil {
		tracked.initialSample = trace
		tracked.recordSampleFailure("initial_sample", sampleErr)
	}
	finishInitial()
	tracked.command = cmd
	observedCommands.Store(cmd, tracked)
	go tracked.observe(observeCtx)
	return nil
}

// boundedCensus bounds the caller even when a host probe ignores its context:
// the goroutine may outlive the call, but the caller never waits past ctx.
func boundedCensus(ctx context.Context, probe ProcessIdentityProbe, scope ProcessCensusScope) ([]ProcessIdentity, error) {
	type outcome struct {
		processes []ProcessIdentity
		err       error
	}
	result := make(chan outcome, 1)
	trace, _ := ctx.Value(initialSampleKey{}).(*initialSampleTrace)
	if trace != nil {
		trace.enqueued = time.Since(trace.origin).Nanoseconds()
	}
	go func() {
		if trace != nil {
			trace.mark(&trace.started)
		}
		scoped := WithProcessCensusScope(ctx, scope)
		if trace != nil {
			trace.mark(&trace.entered)
		}
		var processes []ProcessIdentity
		var err error
		if trace != nil && trace.probe != nil {
			processes, err = probe.(ProcessCensusDiagnosticProbe).CensusWithDiagnostics(scoped, trace.probe)
			trace.probe.complete.Store(true)
		} else {
			processes, err = probe.Census(scoped)
		}
		if trace != nil {
			trace.mark(&trace.exited)
		}
		result <- outcome{processes: processes, err: err}
	}()
	select {
	case r := <-result:
		return r.processes, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (t *observedCommand) censusScope() ProcessCensusScope {
	t.mu.Lock()
	defer t.mu.Unlock()
	scope := ProcessCensusScope{Leader: t.leader, Owned: make([]ProcessIdentity, 0, len(t.owned))}
	for _, p := range t.owned {
		scope.Owned = append(scope.Owned, p)
	}
	return scope
}

func (t *observedCommand) sample(ctx context.Context) ([]ProcessIdentity, error) {
	processes, err := boundedCensus(ctx, t.probe, t.censusScope())
	if err != nil {
		return nil, err
	}
	return t.acceptSample(ctx, processes)
}

func (t *observedCommand) acceptSample(ctx context.Context, processes []ProcessIdentity) ([]ProcessIdentity, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	// A result racing observation-stop cancellation is not an accepted sample.
	// In particular it cannot discharge any retained identity obligation.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if t.releaseReapedLeader(processes) {
		defer t.stop()
		if !t.joining {
			return processes, nil
		}
		// Preserve last-frame descendants for the joining owner's fresh drain.
	}
	// Before Wait, the unreaped direct child pins its PID. A census can
	// establish its birth even when initial capture failed. The original group
	// is also owned while pinned; no other group establishes ownership.
	if t.pinnedLeader && t.leader.Birth == "" {
		for _, p := range processes {
			if p.PID == t.leader.PID && p.Group == t.leader.Group && p.Birth != "" {
				p.Nonce = t.nonce
				t.leader = p
				t.owned[p.PID] = p
			}
		}
	}
	before := make(map[int]string, len(t.owned))
	for pid, p := range t.owned {
		before[pid] = p.Birth
	}
	t.retireAbsent(processes)
	t.recordDescendants(processes)
	changed := len(before) != len(t.owned)
	for pid, p := range t.owned {
		if birth, ok := before[pid]; !ok || birth != p.Birth {
			changed = true
			break
		}
	}
	if changed {
		t.restartFastLocked()
	}
	return processes, nil
}

// releaseReapedLeader requires t.mu and an accepted complete census. A zombie
// or conflicting birth still occupies the PID: neither is absence. Initial
// sampling has no command key yet, and post-join cleanup has no leader pin.
func (t *observedCommand) releaseReapedLeader(processes []ProcessIdentity) bool {
	if t.command == nil || !t.pinnedLeader {
		return false
	}
	for _, p := range processes {
		if p.PID == t.leader.PID {
			return false
		}
	}
	t.pinnedLeader = false
	if !t.joining {
		observedCommands.CompareAndDelete(t.command, t)
	}
	return true
}

// ownedSnapshot orders the residual roster plus leader anchor, not lifetime
// history, so evidence never depends on map iteration.
func (t *observedCommand) ownedSnapshot() []ProcessIdentity {
	t.mu.Lock()
	defer t.mu.Unlock()
	owned := make([]ProcessIdentity, 0, len(t.owned))
	for _, p := range t.owned {
		owned = append(owned, p)
	}
	sort.Slice(owned, func(i, j int) bool {
		if owned[i].PID != owned[j].PID {
			return owned[i].PID < owned[j].PID
		}
		return owned[i].Birth < owned[j].Birth
	})
	return owned
}

func (t *observedCommand) observe(ctx context.Context) {
	closeDone := sync.OnceFunc(func() { close(t.done) })
	defer closeDone()
	if provider, ok := t.probe.(processCensusProvider); ok {
		provider.ProcessCensusSampler().observe(ctx, t)
	} else {
		t.observeDirect(ctx)
	}
	// Release callers that wait on observation shutdown before the post-context
	// reap check, which can take as long as the leader remains unreaped.
	closeDone()
	if ctx.Err() != nil {
		t.reclaimReapedLeaderAfterStop()
	}
}

func (t *observedCommand) observeDirect(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := t.sample(ctx); err != nil {
				// A census abandoned because observation ended teaches nothing;
				// the post-join census still covers the group and descendants.
				if ctx.Err() != nil {
					return
				}
				t.recordSampleFailure("periodic_sample", err)
			}
		}
	}
}

// absenceWatchInterval is the bounded rate of the post-context single-PID
// absence checks. Each check is one existence probe, not a full census.
const absenceWatchInterval = 100 * time.Millisecond

// absenceWatchBudget bounds how long a stopped observation keeps checking for a
// leader reap. Past it the entry is retained exactly as before: a command that
// is never reaped must not leave a goroutine polling forever.
const absenceWatchBudget = 30 * time.Second

// reclaimReapedLeaderAfterStop reclaims an unclaimed observation entry after its
// context ended, using the optional host single-PID absence capability. Only a
// definitive absence is a reap signal: an unreaped zombie still holds its PID, a
// reused PID is present, and a probe error is never absence. Deletion repeats the
// census-release locking and CompareAndDelete pattern; it retires no descendant,
// emits no evidence and claims no drain. A joining command is left to
// WaitObserved, which owns post-join removal and fresh cleanup.
func (t *observedCommand) reclaimReapedLeaderAfterStop() {
	probe, ok := t.probe.(ProcessIdentityAbsenceProbe)
	if !ok || t.command == nil {
		return
	}
	t.mu.Lock()
	leader := t.leader
	t.mu.Unlock()
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(absenceWatchBudget))
	defer cancel()
	ticker := time.NewTicker(absenceWatchInterval)
	defer ticker.Stop()
	for {
		select {
		case <-t.reapStop:
			return
		case <-ctx.Done():
			return
		default:
		}
		t.mu.Lock()
		watch := t.pinnedLeader && !t.joining
		t.mu.Unlock()
		if !watch {
			return
		}
		if _, present := observedCommands.Load(t.command); !present {
			return
		}
		if gone, err := probe.Absent(ctx, leader); err == nil && gone {
			t.mu.Lock()
			if t.command != nil && t.pinnedLeader && !t.joining {
				t.pinnedLeader = false
				observedCommands.CompareAndDelete(t.command, t)
			}
			t.mu.Unlock()
			return
		}
		select {
		case <-t.reapStop:
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// startedGroupSignalRefusedError records a direct group-signal refusal, not a
// lifecycle verdict. Only uncertain-launch cleanup can resolve it with evidence.
type startedGroupSignalRefusedError struct {
	group int
	phase string
	err   error
}

func (e *startedGroupSignalRefusedError) Error() string { return e.err.Error() }
func (e *startedGroupSignalRefusedError) Unwrap() error { return e.err }

// SignalPhase identifies the refused signal without changing its errno cause.
func (e *startedGroupSignalRefusedError) SignalPhase() string { return e.phase }

func stopUncertainLaunch(ctx context.Context, cmd *exec.Cmd, probe ProcessIdentityProbe, nonce string, id ProcessIdentity, killGroup func(*exec.Cmd) (bool, error)) (ProcessEvidence, error) {
	e, _, err := stopUncertainLaunchFacts(ctx, cmd, probe, nonce, id, killGroup)
	return e, err
}

func stopUncertainLaunchFacts(ctx context.Context, cmd *exec.Cmd, probe ProcessIdentityProbe, nonce string, id ProcessIdentity, killGroup func(*exec.Cmd) (bool, error)) (ProcessEvidence, ProcessFinishFacts, error) {
	facts := ProcessFinishFacts{Uncertainty: "sticky"}
	evidence := ProcessEvidence{Nonce: nonce, Leader: id, Reason: "launch identity uncertain"}
	if cmd == nil || cmd.Process == nil {
		err := errors.New("uncertain launch requires a started command")
		evidence.Reason += "; " + err.Error()
		return evidence, facts, err
	}
	var cancelErr, signalErr error
	var ownedGroup bool
	if value, ok := terminationCommands.Load(cmd); ok {
		ownedGroup, signalErr = value.(*terminationController).stop()
	} else {
		if cmd.Cancel != nil {
			cancelErr = cmd.Cancel()
		}
		ownedGroup, signalErr = killGroup(cmd)
		if (!ownedGroup || signalErr != nil) && cmd.Cancel == nil {
			_ = cmd.Process.Kill()
		}
	}
	var censusErr error
	var survivors []int
	var tracked *observedCommand
	if ownedGroup {
		// Group ownership comes from spawn attributes, never a failed identity probe.
		leader := ProcessIdentity{PID: cmd.Process.Pid, Group: cmd.Process.Pid}
		tracked = &observedCommand{probe: probe, nonce: nonce, leader: leader, owned: make(map[int]ProcessIdentity), pinnedLeader: true}
		firstCensus := true
		for {
			rows, err := tracked.sample(ctx)
			if err != nil {
				censusErr = err
				tracked.recordSampleFailure("uncertain_sample", err)
				evidence.Reason += fmt.Sprintf("; process census unavailable: %v", err)
				break
			}
			_, live, unknown := tracked.liveProcesses(rows)
			// Only the first fresh complete census can exonerate a refusal.
			// Live members or identity uncertainty keep it hard, even if later
			// samples become empty. An uncertain launch still never claims drain.
			if refused, ok := signalErr.(*startedGroupSignalRefusedError); firstCensus && ok && refused.group == leader.Group && len(live) == 0 && !unknown && ctx.Err() == nil {
				signalErr = nil
			}
			firstCensus = false
			survivors = nil
			for _, p := range live {
				survivors = append(survivors, p.PID)
			}
			if len(survivors) == 0 {
				break
			}
			timer := time.NewTimer(5 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
			case <-timer.C:
			}
			if ctx.Err() != nil {
				break
			}
		}
	}
	if tracked != nil {
		evidence.Owned = tracked.ownedSnapshot()
	}
	if len(survivors) > 0 {
		sort.Ints(survivors)
		names := make([]string, 0, len(survivors))
		for _, pid := range survivors {
			names = append(names, fmt.Sprintf("pid %d", pid))
		}
		evidence.Reason += "; owned process remains after uncertain launch (last observed): " + strings.Join(names, ", ")
	}
	_ = waitConfiguredCommand(ctx, cmd)
	evidence.Joined = cmd.ProcessState != nil
	// Even an empty group cannot resolve an unverified launch or missed escapes.
	if tracked != nil {
		facts.OutageCount = tracked.finishFacts().OutageCount
	}
	return evidence, facts, errors.Join(cancelErr, signalErr, censusErr)
}
