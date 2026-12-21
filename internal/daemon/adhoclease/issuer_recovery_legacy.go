package adhoclease

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/procidentity"
)

const (
	proofDispatcherIdentity = dispatcherIdentityKind
	proofLegacyAttested     = "legacy_drain_roster_attested"
	recoveryObservationKind = "recovery_observation"
)

// unresolvedDrainWhere matches drain rows (aliased as d) with neither a resolved
// phase nor a confirmed recovery observation. The observation preserves the proof
// without rewriting the drain row. Same-run admission uses strict mode because
// it authorizes a new execution in the same workspace. A raw not_started row
// supplies no native no-start proof: processObserver.Finished writes drained
// for a proven no-start.
func unresolvedDrainWhere(strict bool) string {
	resolved := "('not_started','drained')"
	if strict {
		resolved = "('drained')"
	}
	return `d.phase NOT IN ` + resolved + ` AND NOT EXISTS (
 SELECT 1 FROM adhoc_operations o, json_each(json_extract(CAST(o.payload AS TEXT),'$.value.recovered_drains')) r
 WHERE o.lease_token=d.lease_token AND o.kind='` + recoveryObservationKind + `' AND o.state='confirmed' AND r.value=d.execution_id)`
}

var (
	// ErrBindingLegacyAttestationRequired refuses a binding recorded without
	// dispatcher identity until the operator attests the host and PID namespace.
	ErrBindingLegacyAttestationRequired = errors.Join(ErrBindingOwnerUnproven,
		errors.New("this binding was recorded without dispatcher identity: rerun with --legacy-host-attestation after confirming this is the machine and PID namespace that ran it"))
	// ErrBindingLegacyNoDrain refuses a legacy binding whose run recorded no owner.
	ErrBindingLegacyNoDrain = errors.Join(ErrBindingOwnerUnproven,
		errors.New("this binding was recorded without dispatcher identity and its run recorded no execution drain"))
)

func legacyRefusal(reason string) error {
	return errors.Join(ErrBindingOwnerUnproven, errors.New("legacy owner proof: "+reason))
}

// recoveryCensus is one recovery attempt's observation, shared by the owner and
// drain gates so both judge the same view.
type recoveryCensus struct {
	table       procidentity.IndependentTable
	boot        time.Time
	resolveExec func(context.Context, procidentity.NativeProcess) (procidentity.Identity, string, error)
	settleExit  func(context.Context, procidentity.NativeProcess) error
	// resolveImage reads the kernel image path of a coherent pre-exec row.
	resolveImage func(context.Context, procidentity.NativeProcess) (string, error)
}

// RecoveryObservation is one admitted attempt's evidence. It is recorded as its
// own append-only operation, never in the audit intent, so a retry after a reboot
// still matches the original request.
type RecoveryObservation struct {
	Proof         string                          `json:"proof"`
	Sequence      int                             `json:"attempt"`
	AuditID       string                          `json:"audit_operation_id"`
	ObservedAt    string                          `json:"observed_at"`
	CensusHost    daemonproto.ProcessHostIdentity `json:"census_host"`
	BootTime      string                          `json:"boot_time,omitempty"`
	SameBoot      bool                            `json:"same_boot"`
	IssuerPresent bool                            `json:"issuer_present"`
	Rebooted      bool                            `json:"rebooted"`
	Checked       []execproc.ProcessIdentity      `json:"checked,omitempty"`
	Waived        []string                        `json:"waived_drains,omitempty"`
	Recovered     []string                        `json:"recovered_drains,omitempty"`
}

var (
	captureRecoveryTable = procidentity.CaptureIndependentTable
	recoveryBootTime     = procidentity.BootTime
)

func captureRecoveryCensus(ctx context.Context, fixture *recoveryCensusProbe) (recoveryCensus, error) {
	readTable, readBoot := captureRecoveryTable, recoveryBootTime
	if fixture != nil {
		readTable, readBoot = fixture.table, fixture.boot
	}
	table, err := readTable(ctx)
	if err != nil {
		return recoveryCensus{}, err
	}
	boot, err := readBoot()
	if err != nil || boot.IsZero() {
		boot = time.Time{}
	}
	return recoveryCensus{table: table, boot: boot, resolveExec: table.ResolvePreExec, settleExit: table.SettleExit, resolveImage: table.ResolvePreExecImage}, nil
}

// proveBindingSettleable judges the owner and drain gates on one fresh census, so
// both see the same view. Each settlement effect proves them again.
func (s *Store) proveBindingSettleable(ctx context.Context, g Grant, binding string, req BindingRecoveryRequest, admitted []string) (RecoveryObservation, error) {
	census, err := captureRecoveryCensus(ctx, s.testRecoveryCensus)
	if err != nil {
		return RecoveryObservation{}, ErrBindingOwnerUnproven
	}
	obs, err := s.checkBindingOwner(ctx, g, binding, req, census)
	if err != nil {
		return obs, err
	}
	obs.ObservedAt = timefmt.Format(s.now().UTC())
	if req.AcceptUnprovenDrain {
		if obs.Proof != proofDispatcherIdentity {
			return obs, ErrBindingOwnerUnproven
		}
		obs.Waived, err = s.auditedDrains(ctx, g, census)
		// A reused PID may disappear while the provider settles. Never broaden
		// the original waiver to cover a newly conflicted execution.
		if err == nil && len(admitted) == 0 && len(obs.Waived) == 0 {
			return obs, ErrBindingDrainUnproven
		}
		if len(admitted) != 0 {
			for _, id := range obs.Waived {
				if !slices.Contains(admitted, id) {
					return obs, ErrBindingDrainUnproven
				}
			}
		}
		return obs, err
	}
	obs.Recovered, err = recoverFencedDrains(ctx, s.db, g, census, obs.Rebooted)
	return obs, err
}

type legacyDrain struct {
	raw       []byte
	execution string
	runner    execproc.ProcessIdentity
	evidence  execproc.ProcessEvidence
	phase     string
	hasProof  bool
}

func (s *Store) legacyDrains(ctx context.Context, g Grant) ([]legacyDrain, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT execution_id,runner_pid,runner_start_identity,phase,drain_receipt FROM adhoc_execution_drains WHERE lease_token=? ORDER BY execution_id`, g.Run.Lease.Token)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []legacyDrain
	for rows.Next() {
		var d legacyDrain
		var raw []byte
		if err := rows.Scan(&d.execution, &d.runner.PID, &d.runner.Birth, &d.phase, &raw); err != nil {
			return nil, err
		}
		if len(raw) != 0 {
			d.raw = raw
			if err := daemonproto.DecodeClosed(raw, &d.evidence); err != nil || d.evidence.Nonce != d.execution {
				return nil, legacyRefusal("an execution drain receipt is unreadable or names another execution: " + fmt.Sprint(err))
			}
			d.hasProof = true
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// locationRoots are where a run's processes could execute from: its source
// checkout and every managed workspace of this runtime, by both spellings.
func (s *Store) locationRoots(g Grant) []string {
	var roots []string
	for _, root := range []string{g.SourceRoot, s.layout.Workspaces()} {
		roots = append(roots, filepath.Clean(root))
		if real, err := filepath.EvalSymlinks(root); err == nil && real != root {
			roots = append(roots, real)
		}
	}
	return roots
}

func pathWithin(path, root string) bool {
	rel, err := filepath.Rel(root, filepath.Clean(path))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// legacyOwnerProof admits a binding recorded without dispatcher identity. Its rows
// carry no host or namespace identity, so the operator's attestation is required.
// With no reboot since the recorded births, every recorded owner must be absent
// from the complete census, with no live process in a recorded group, running
// from the source or the run's workspaces, or of unresolvable location (Darwin
// records a relative launch path as spelled). A reboot since every recorded birth
// proves those processes dead; a same-PID row born after the boot is reuse.
func (s *Store) legacyOwnerProof(ctx context.Context, g Grant, req BindingRecoveryRequest, census recoveryCensus) (RecoveryObservation, error) {
	obs := RecoveryObservation{Proof: proofLegacyAttested, CensusHost: census.table.Host, IssuerPresent: s.issuerDirectory != ""}
	if req.LegacyHostAttestation == "" {
		return obs, ErrBindingLegacyAttestationRequired
	}
	if !nativeOwnerIdentity() {
		return obs, legacyRefusal("this host does not prove native process owners")
	}
	drains, err := s.legacyDrains(ctx, g)
	if err != nil {
		return obs, err
	}
	return judgeLegacyOwners(ctx, obs, drains, census, s.locationRoots(g), int64(os.Geteuid()), procidentity.Probe)
}

func judgeLegacyOwners(ctx context.Context, obs RecoveryObservation, drains []legacyDrain, census recoveryCensus, roots []string, euid int64, reprobe func(int) (procidentity.Identity, error)) (RecoveryObservation, error) {
	if len(drains) == 0 {
		return obs, ErrBindingLegacyNoDrain
	}
	owners := map[int]execproc.ProcessIdentity{}
	groups := map[int]bool{}
	add := func(id execproc.ProcessIdentity) bool {
		if id.PID <= 1 || id.Birth == "" {
			return false
		}
		if _, err := timefmt.Parse(id.Birth); err != nil {
			return false
		}
		owners[id.PID] = id
		if id.Group > 0 {
			groups[id.Group] = true
		}
		return true
	}
	for _, d := range drains {
		if !d.hasProof {
			return obs, legacyRefusal("an execution drain has no receipt naming its processes")
		}
		if !add(d.runner) || !add(d.evidence.Leader) {
			return obs, legacyRefusal("an execution drain records no usable runner or leader identity")
		}
		for _, id := range d.evidence.Owned {
			if !add(id) {
				return obs, legacyRefusal("an execution drain's roster has an unusable identity")
			}
		}
	}
	// The census must carry the same native host identity a dispatcher
	// identity records; without it the process view is not bound to a host.
	if !daemonproto.ValidLifecycleDigest(census.table.Host.ScopeID) || !daemonproto.ValidLifecycleDigest(census.table.Host.BootID) {
		return obs, legacyRefusal("this host cannot prove a complete native process view")
	}
	if census.boot.IsZero() {
		return obs, legacyRefusal("the host boot time is unreadable")
	}
	if census.table.OperatorUID != euid {
		return obs, legacyRefusal("the census was taken for another user")
	}
	obs.BootTime = timefmt.Format(census.boot)
	before, after := 0, 0
	var earliest time.Time
	for _, id := range owners {
		birth, _ := timefmt.Parse(id.Birth)
		if earliest.IsZero() || birth.Before(earliest) {
			earliest = birth
		}
		if birth.Before(census.boot) {
			before++
		} else {
			after++
		}
		obs.Checked = append(obs.Checked, id)
	}
	slices.SortFunc(obs.Checked, func(a, b execproc.ProcessIdentity) int { return a.PID - b.PID })
	switch {
	case after == len(owners):
		obs.SameBoot = true
	case before == len(owners):
		obs.Rebooted = true
	default:
		return obs, legacyRefusal("the recorded processes straddle the current boot")
	}
	contains := func(_ context.Context, path string) (bool, error) {
		for _, root := range roots {
			if pathWithin(path, root) {
				return true, nil
			}
		}
		return false, nil
	}
	byPID := make(map[int]procidentity.NativeProcess, len(census.table.Processes))
	for _, row := range census.table.Processes {
		byPID[row.Process.PID] = row
	}
	for _, row := range census.table.Processes {
		pid := strconv.Itoa(row.Process.PID)
		observed, err := timefmt.Parse(row.Process.Birth)
		if err != nil || observed.IsZero() {
			return obs, legacyRefusal("PID " + pid + " has no readable birth")
		}
		_, recordedPID := owners[row.Process.PID]
		related := recordedPID || groups[row.Process.Group]
		if row.UID < 0 && (related || !observed.Before(earliest)) {
			return obs, legacyRefusal("PID " + pid + " owner is unreadable")
		}
		if obs.Rebooted {
			// A reboot after every recorded start ended those processes. The
			// boot time moves when the clock is stepped (Linux btime), so a
			// recorded PID or group of this user still refuses rather than
			// being taken for reuse.
			if observed.Before(census.boot) {
				return obs, legacyRefusal("PID " + pid + " is live but reports a birth before the current boot")
			}
			if related && row.UID == euid {
				return obs, legacyRefusal("PID " + pid + " of this user holds a recorded PID or group after an apparent reboot")
			}
			// The location check still applies, for a descendant that left
			// the recorded groups when the reboot was only a clock step.
			if row.UID != euid {
				continue
			}
		} else {
			if recorded, ok := owners[row.Process.PID]; ok {
				if row.ReadError != nil || row.UID != euid {
					return obs, legacyRefusal("recorded PID " + pid + " is present and unreadable or owned by another user")
				}
				birth, _ := timefmt.Parse(recorded.Birth)
				if (procidentity.Identity{StartedAt: birth}).Matches(procidentity.Identity{StartedAt: observed}) {
					return obs, ErrBindingOwnerLive
				}
				return obs, legacyRefusal("recorded PID " + pid + " is present with another birth")
			}
			if groups[row.Process.Group] {
				return obs, legacyRefusal("PID " + pid + " is live in a recorded process group")
			}
			// A process born before the run's earliest recorded owner cannot
			// descend from it, so only later births need attributing.
			if row.UID != euid || observed.Before(earliest) {
				continue
			}
		}
		exe, argv0 := row.Identity.Exe, row.Argv0
		if row.ReadError != nil {
			parent, ok := byPID[row.Process.ParentPID]
			pending := row.PendingExec()
			if pending && legacyForkRelated(row, byPID, owners, groups) {
				return obs, legacyRefusal("PID " + pid + " is a pre-exec descendant of a recorded owner or group")
			}
			unreadable := func() error {
				return legacyRefusal("PID " + pid + " of this user, born during or after the run, is unreadable: " + row.ReadError.Error())
			}
			// A re-read that finds the process exiting waits, within the
			// inspection bound, for the kernel to report it exited or gone.
			// Exiting itself is never taken for either.
			notRunning := func(err error) bool {
				if errors.Is(err, procidentity.ErrProcessExiting) && census.settleExit != nil {
					err = census.settleExit(ctx, row)
				}
				return errors.Is(err, procidentity.ErrProcessGone) || errors.Is(err, procidentity.ErrProcessExited)
			}
			// A process that never executed still runs the image it inherited.
			// With no recorded ancestry in view, the kernel's path for that
			// image is judged exactly as an executed process's is, so one that
			// escaped the recorded groups and lost its ancestry is admitted on
			// the same terms as an executed one (KB 49a7779f).
			image, imageErr := "", error(procidentity.ErrProcessUnverifiable)
			if pending && census.resolveImage != nil {
				image, imageErr = census.resolveImage(ctx, row)
			}
			switch {
			case imageErr == nil:
				exe, argv0 = image, ""
			case errors.Is(row.ReadError, procidentity.ErrProcessNotExec) && errors.Is(row.ReadError, procidentity.ErrReadError) && !pending:
				return obs, unreadable()
			case errors.Is(row.ReadError, procidentity.ErrProcessNotExec) && ok && parent.ReadError == nil && parent.UID == euid &&
				(!pending || runtime.GOOS != "linux"):
				// A process that has not executed runs its parent's image, so
				// its location is its parent's.
				exe, argv0 = parent.Identity.Exe, parent.Argv0
			case pending:
				if !ok || census.resolveExec == nil {
					return obs, unreadable()
				}
				again, arg, err := census.resolveExec(ctx, row)
				if err != nil && notRunning(err) {
					continue
				}
				if err != nil || !again.StartedAt.Equal(observed) {
					return obs, unreadable()
				}
				exe, argv0 = again.Exe, arg
			default:
				// One direct re-read of the same process: gone or exited means
				// it is not running; the same birth now readable is judged by
				// its executable. Anything else stays unattributable.
				again, err := reprobe(row.Process.PID)
				if err != nil && notRunning(err) {
					continue
				}
				if err != nil || !(procidentity.Identity{StartedAt: observed}).Matches(again) {
					return obs, unreadable()
				}
				exe, argv0 = again.Exe, ""
			}
		}
		// A location that cannot be judged holds the binding as firmly as a hit,
		// under its own reason: it is not evidence of a checkout process.
		switch hit, err := procidentity.ExecutableLocationHit(ctx, exe, argv0, false, contains); {
		case err != nil:
			return obs, legacyRefusal("PID " + pid + " of this user has an executable location that cannot be resolved (recorded as " + strconv.Quote(exe) + "): " + err.Error())
		case hit:
			return obs, legacyRefusal("PID " + pid + " may run from the source checkout or a managed workspace")
		}
	}
	return obs, nil
}

// A later exec cannot clear ancestry already visible in the census.
func legacyForkRelated(row procidentity.NativeProcess, byPID map[int]procidentity.NativeProcess, owners map[int]execproc.ProcessIdentity, groups map[int]bool) bool {
	for remaining := len(byPID); remaining > 0; remaining-- {
		if _, recorded := owners[row.Process.ParentPID]; recorded || groups[row.Process.Group] {
			return true
		}
		parent, ok := byPID[row.Process.ParentPID]
		if !ok {
			return false
		}
		childBirth, childErr := timefmt.Parse(row.Process.Birth)
		parentBirth, parentErr := timefmt.Parse(parent.Process.Birth)
		if childErr != nil || parentErr != nil || parentBirth.After(childBirth) {
			return true // An incoherent chain cannot establish a foreign fork.
		}
		row = parent
	}
	return true // A cycle is unresolved ancestry.
}

// recoverFencedDrains accepts a drain left unknown only by a fenced sampler, through
// the existing positive-proof owner execproc.RecoverProcessEvidence. Every other
// unknown reason, and a running or draining row without a receipt, stays unproven.
func recoverFencedDrains(ctx context.Context, q bindingRecoveryReader, g Grant, census recoveryCensus, rebooted bool) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT execution_id,phase,drain_receipt FROM adhoc_execution_drains WHERE lease_token=?`, g.Run.Lease.Token)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var recovered []string
	for rows.Next() {
		var nonce, phase string
		var raw []byte
		if err := rows.Scan(&nonce, &phase, &raw); err != nil {
			return nil, err
		}
		recoveredNow, err := recoverFencedDrain(nonce, phase, raw, census, rebooted)
		if err != nil {
			return nil, err
		}
		if recoveredNow {
			recovered = append(recovered, nonce)
		}
	}
	return recovered, rows.Err()
}

// recoverFencedDrain reports whether a drain row is already proven (false, nil) or
// recovered by this census (true, nil); anything else is unproven.
func recoverFencedDrain(nonce, phase string, raw []byte, census recoveryCensus, rebooted bool) (bool, error) {
	var proof execproc.ProcessEvidence
	if nonce == "" || len(raw) == 0 || daemonproto.DecodeClosed(raw, &proof) != nil || proof.Nonce != nonce {
		return false, ErrBindingDrainUnproven
	}
	if processDrainConfirmed(proof) && (phase == "drained" || phase == "not_started" && proof.NotStarted) {
		return false, nil
	}
	if phase != "unknown" || !onlySamplingOutage(proof.Reason) {
		return false, ErrBindingDrainUnproven
	}
	// The census topology, as the project census builds it: rows with a birth
	// and group, which RecoverProcessEvidence judges by parent chain. A row
	// with a birth but no group (a kernel thread) is left out unless its PID or
	// parent is in the roster; a row without a birth cannot be related at all
	// and refuses.
	roster := map[int]bool{proof.Leader.PID: true}
	groups := map[int]bool{proof.Leader.Group: true}
	for _, id := range proof.Owned {
		roster[id.PID], groups[id.Group] = true, true
	}
	var current []execproc.ProcessIdentity
	for _, row := range census.table.Processes {
		observed, err := timefmt.Parse(row.Process.Birth)
		if err != nil || observed.IsZero() {
			return false, ErrBindingDrainUnproven
		}
		if row.Process.Group <= 0 {
			if roster[row.Process.PID] || roster[row.Process.ParentPID] {
				return false, ErrBindingDrainUnproven
			}
			continue
		}
		if rebooted && !observed.Before(census.boot) {
			continue
		}
		current = append(current, row.Process)
	}
	facts := execproc.ProcessFinishFacts{Uncertainty: "snapshot_unavailable", OutageCount: 1}
	out, _, err := execproc.RecoverProcessEvidence(proof, facts, current, nil)
	if err != nil || !out.DrainKnown {
		return false, errors.Join(ErrBindingDrainUnproven, fmt.Errorf("execution %s: %w", nonce, err))
	}
	return true, nil
}

// onlySamplingOutage reports whether a drain reason records a sampler fence and
// no issue but sampling outages: the fence, stale sampler results and snapshot
// unavailability. Any other issue key made the drain sticky. The reason lists
// every "key=count" before the first "key: detail", so a key list that never
// reaches a detail may have been cut short and is refused.
func onlySamplingOutage(reason string) bool {
	fenced, complete := false, false
	for i, part := range strings.Split(reason, "; ") {
		if i == 0 {
			continue
		}
		if strings.Contains(part, ": ") {
			complete = true
			break
		}
		key, count, ok := strings.Cut(part, "=")
		if !ok || count == "" || strings.Trim(count, "0123456789") != "" {
			return false
		}
		switch {
		case key == "sampler_fenced":
			fenced = true
		case key == "outages" || key == "sampler_stale_result" || strings.HasSuffix(key, "_unavailable"):
		default:
			return false
		}
	}
	return fenced && complete
}

func (s *Store) recordRecoveryObservation(ctx context.Context, q *sql.Conn, g Grant, binding, audit string, obs RecoveryObservation) error {
	var attempts int
	prefix := recoveryObservationKind + ":" + audit + ":"
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM adhoc_operations WHERE lease_token=? AND kind=?`, g.Run.Lease.Token, recoveryObservationKind).Scan(&attempts); err != nil {
		return err
	}
	obs.Sequence, obs.AuditID = attempts+1, audit
	op, err := NewOperation(recoveryObservationKind, obs)
	if err != nil {
		return err
	}
	op.ID = bindingOperationID(s.authorityID, binding, prefix+strconv.Itoa(obs.Sequence))
	return s.insertConfirmedBindingOperation(ctx, q, g, op)
}
