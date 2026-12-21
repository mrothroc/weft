package adhoclease

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/procidentity"
)

const legacyTestUID = 501

var (
	legacyBoot   = time.Date(2026, 11, 9, 8, 0, 0, 0, time.UTC)
	legacyRunner = execproc.ProcessIdentity{PID: 52327, Birth: timefmt.Format(legacyBoot.Add(14 * 24 * time.Hour))}
	legacyLeader = execproc.ProcessIdentity{PID: 52884, Group: 52884, Birth: timefmt.Format(legacyBoot.Add(14*24*time.Hour + time.Minute)), Nonce: "execution-1"}
	legacyChild  = execproc.ProcessIdentity{PID: 8012, ParentPID: 52884, Group: 52884, Birth: timefmt.Format(legacyBoot.Add(14*24*time.Hour + 2*time.Minute)), Nonce: "execution-1"}
	legacyRoots  = []string{"/src/project", "/runtime/workspaces"}
	legacyHost   = daemonproto.ProcessHostIdentity{ScopeID: strings.Repeat("a", 64), BootID: strings.Repeat("b", 64)}
)

// legacyReprobe reports every re-read process as still unreadable unless a test
// replaces it.
var legacyReprobe = func(int) (procidentity.Identity, error) {
	return procidentity.Identity{}, procidentity.ErrProcessUnverifiable
}

func legacyTestDrain() legacyDrain {
	evidence := execproc.ProcessEvidence{Nonce: "execution-1", Leader: legacyLeader, Owned: []execproc.ProcessIdentity{legacyLeader, legacyChild}, Joined: true,
		Reason: "observed process identity/census uncertain; sampler_fenced=1; sampler_fenced: subscription stopped; queued results cannot mutate ownership"}
	return legacyDrain{execution: "execution-1", runner: legacyRunner, evidence: evidence, phase: "unknown", hasProof: true}
}

func legacyRow(pid, parent, group int, birth time.Time, exe string) procidentity.NativeProcess {
	return procidentity.NativeProcess{Process: execproc.ProcessIdentity{PID: pid, ParentPID: parent, Group: group, Birth: timefmt.Format(birth)},
		UID: legacyTestUID, Identity: procidentity.Identity{Exe: exe, StartedAt: birth}, Argv0: exe}
}

func judgeLegacy(t *testing.T, boot time.Time, rows ...procidentity.NativeProcess) (RecoveryObservation, error) {
	t.Helper()
	census := recoveryCensus{table: procidentity.IndependentTable{Host: legacyHost, OperatorUID: legacyTestUID, Processes: rows}, boot: boot}
	return judgeLegacyOwners(t.Context(), RecoveryObservation{Proof: proofLegacyAttested}, []legacyDrain{legacyTestDrain()}, census, legacyRoots, legacyTestUID, legacyReprobe)
}

func requireLegacyRefusal(t *testing.T, name, want string, err error) {
	t.Helper()
	if !errors.Is(err, ErrBindingOwnerUnproven) || errors.Is(err, ErrBindingOwnerLive) || !strings.Contains(err.Error(), want) {
		t.Fatalf("%s: want an unproven refusal naming %q, got %v", name, want, err)
	}
	t.Logf("%s refused: %s", name, want)
}

func TestLegacyOwnerProofAdmitsOnlyAbsentOwners(t *testing.T) {
	during := legacyBoot.Add(14*24*time.Hour + time.Hour)
	before := legacyBoot.Add(time.Hour)
	unrelated := []procidentity.NativeProcess{
		legacyRow(900, 1, 900, before, "/usr/bin/ssh"),
		legacyRow(901, 1, 901, during, "/opt/homebrew/bin/tmux"),
		legacyRow(902, 1, 902, during, "/other/checkout/bin/tool"),
	}
	obs, err := judgeLegacy(t, legacyBoot, unrelated...)
	if err != nil || !obs.SameBoot || obs.Rebooted || len(obs.Checked) != 3 {
		t.Fatalf("absence control: same_boot=%v rebooted=%v checked=%d: %v", obs.SameBoot, obs.Rebooted, len(obs.Checked), err)
	}
	t.Log("same boot: three recorded owners absent and three unrelated processes admitted")

	runnerBirth, _ := timefmt.Parse(legacyRunner.Birth)
	if _, err := judgeLegacy(t, legacyBoot, legacyRow(legacyRunner.PID, 1, legacyRunner.PID, runnerBirth, "/usr/local/bin/weft")); !errors.Is(err, ErrBindingOwnerLive) {
		t.Fatalf("live recorded runner was not refused as live: %v", err)
	}
	t.Log("recorded runner live: refused as owner live")

	_, err = judgeLegacy(t, legacyBoot, legacyRow(legacyChild.PID, 1, legacyChild.PID, during, "/usr/bin/true"))
	requireLegacyRefusal(t, "PID reuse with another birth", "present with another birth", err)

	reused := legacyRow(legacyLeader.PID, 1, legacyLeader.PID, mustParse(t, legacyLeader.Birth), "/usr/bin/true")
	reused.UID = legacyTestUID + 1
	_, err = judgeLegacy(t, legacyBoot, reused)
	requireLegacyRefusal(t, "same PID with another UID", "owned by another user", err)

	_, err = judgeLegacy(t, legacyBoot, legacyRow(7000, 1, legacyLeader.Group, during, "/usr/bin/true"))
	requireLegacyRefusal(t, "live process in a recorded group", "recorded process group", err)

	_, err = judgeLegacy(t, legacyBoot, legacyRow(7001, 1, 7001, during, "/runtime/workspaces/abc/tree/bin/engine"))
	requireLegacyRefusal(t, "live process at the workspace location", "managed workspace", err)

	_, err = judgeLegacy(t, legacyBoot, legacyRow(7002, 1, 7002, during, "/src/project/bin/server"))
	requireLegacyRefusal(t, "live process at the source location", "managed workspace", err)

	if _, err := judgeLegacy(t, legacyBoot, legacyRow(7003, 1, 7003, before, "/src/project/bin/server")); err != nil {
		t.Fatalf("a process born before the run was attributed to it: %v", err)
	}
	t.Log("a source-located process born before the run cannot descend from it and was admitted")

	unowned := legacyRow(7008, 1, 7008, during, "/runtime/workspaces/abc/tree/bin/engine")
	unowned.UID = -1
	_, err = judgeLegacy(t, legacyBoot, unowned)
	requireLegacyRefusal(t, "a row whose owner is unreadable", "owner is unreadable", err)

	unreadable := legacyRow(7004, 1, 7004, during, "")
	unreadable.ReadError = errors.New("identity observation unavailable")
	_, err = judgeLegacy(t, legacyBoot, unreadable)
	requireLegacyRefusal(t, "an unreadable row born during the run", "is unreadable", err)

	sampled := func(rows ...procidentity.NativeProcess) recoveryCensus {
		return recoveryCensus{table: procidentity.IndependentTable{Host: legacyHost, OperatorUID: legacyTestUID, Processes: rows}, boot: legacyBoot}
	}
	gone := func(int) (procidentity.Identity, error) { return procidentity.Identity{}, procidentity.ErrProcessGone }
	if _, err := judgeLegacyOwners(t.Context(), RecoveryObservation{}, []legacyDrain{legacyTestDrain()}, sampled(unreadable), legacyRoots, legacyTestUID, gone); err != nil {
		t.Fatalf("an unreadable row gone on re-read was refused: %v", err)
	}
	readable := func(exe string) func(int) (procidentity.Identity, error) {
		return func(int) (procidentity.Identity, error) {
			return procidentity.Identity{Exe: exe, StartedAt: during}, nil
		}
	}
	if _, err := judgeLegacyOwners(t.Context(), RecoveryObservation{}, []legacyDrain{legacyTestDrain()}, sampled(unreadable), legacyRoots, legacyTestUID, readable("/usr/bin/true")); err != nil {
		t.Fatalf("an unreadable row readable and unrelated on re-read was refused: %v", err)
	}
	_, err = judgeLegacyOwners(t.Context(), RecoveryObservation{}, []legacyDrain{legacyTestDrain()}, sampled(unreadable), legacyRoots, legacyTestUID, readable("/src/project/bin/server"))
	requireLegacyRefusal(t, "an unreadable row re-read at the source location", "managed workspace", err)
	t.Log("a transiently unreadable row is re-read once: gone admits, an unrelated executable admits, a source executable refuses")

	unreadable.Process.Birth = timefmt.Format(before)
	if _, err := judgeLegacy(t, legacyBoot, unreadable); err != nil {
		t.Fatalf("an unreadable row born before the run was refused: %v", err)
	}

	fork := legacyRow(7005, 7006, 7005, during, "")
	fork.ReadError = errors.Join(errors.New("census identity"), procidentity.ErrProcessNotExec)
	_, err = judgeLegacy(t, legacyBoot, fork, legacyRow(7006, 1, 7006, during, "/runtime/workspaces/abc/tree/bin/engine"))
	requireLegacyRefusal(t, "an unexecuted fork of a workspace process", "managed workspace", err)
	if _, err := judgeLegacy(t, legacyBoot, fork, legacyRow(7006, 1, 7006, during, "/usr/bin/ssh")); err != nil {
		t.Fatalf("an unexecuted fork of an unrelated process was refused: %v", err)
	}
	_, err = judgeLegacy(t, legacyBoot, fork)
	requireLegacyRefusal(t, "an unexecuted fork whose parent is gone", "is unreadable", err)

	unproven := recoveryCensus{table: procidentity.IndependentTable{OperatorUID: legacyTestUID}, boot: legacyBoot}
	_, err = judgeLegacyOwners(t.Context(), RecoveryObservation{}, []legacyDrain{legacyTestDrain()}, unproven, legacyRoots, legacyTestUID, legacyReprobe)
	requireLegacyRefusal(t, "a census without a native host identity", "complete native process view", err)

	_, err = judgeLegacy(t, time.Time{})
	requireLegacyRefusal(t, "unreadable boot time", "boot time is unreadable", err)

	straddle := legacyBoot.Add(14*24*time.Hour + 90*time.Second)
	_, err = judgeLegacy(t, straddle)
	requireLegacyRefusal(t, "owners straddling the boot", "straddle", err)

	census := recoveryCensus{table: procidentity.IndependentTable{Host: legacyHost, OperatorUID: legacyTestUID + 1}, boot: legacyBoot}
	_, err = judgeLegacyOwners(t.Context(), RecoveryObservation{}, []legacyDrain{legacyTestDrain()}, census, legacyRoots, legacyTestUID, legacyReprobe)
	requireLegacyRefusal(t, "a census for another user", "another user", err)

	if _, err := judgeLegacyOwners(t.Context(), RecoveryObservation{}, nil, census, legacyRoots, legacyTestUID, legacyReprobe); !errors.Is(err, ErrBindingLegacyNoDrain) {
		t.Fatalf("a legacy binding with no drain rows was not refused: %v", err)
	}
	unproofed := legacyTestDrain()
	unproofed.hasProof, unproofed.phase = false, "running"
	_, err = judgeLegacyOwners(t.Context(), RecoveryObservation{}, []legacyDrain{unproofed}, recoveryCensus{table: census.table, boot: legacyBoot}, legacyRoots, legacyTestUID+1, legacyReprobe)
	requireLegacyRefusal(t, "a running drain without a receipt", "no receipt", err)
}

func TestLegacyOwnerProofAfterReboot(t *testing.T) {
	boot := legacyBoot.Add(20 * 24 * time.Hour)
	reuse := legacyRow(legacyLeader.PID, 1, legacyLeader.Group, boot.Add(time.Minute), "/src/project/bin/server")
	reuse.UID = 0
	elsewhere := legacyRow(7100, 1, 7100, boot.Add(time.Hour), "/usr/bin/true")
	obs, err := judgeLegacy(t, boot, reuse, elsewhere)
	if err != nil || !obs.Rebooted || obs.SameBoot {
		t.Fatalf("reboot did not prove the recorded owners dead: rebooted=%v: %v", obs.Rebooted, err)
	}
	t.Log("after a reboot, another user's process reusing the recorded leader PID and group was reuse, not an owner")
	// A stepped clock can make one boot look like two (Linux btime moves with
	// the clock), so a recorded PID or group of this user still refuses.
	stepped := legacyRow(legacyRunner.PID, 1, legacyRunner.PID, boot.Add(time.Minute), "/usr/local/bin/weft")
	_, err = judgeLegacy(t, boot, stepped)
	requireLegacyRefusal(t, "a recorded PID of this user live after an apparent reboot", "after an apparent reboot", err)
	member := legacyRow(7102, 1, legacyLeader.Group, boot.Add(time.Minute), "/usr/bin/true")
	_, err = judgeLegacy(t, boot, member)
	requireLegacyRefusal(t, "a recorded group member of this user live after an apparent reboot", "after an apparent reboot", err)
	escaped := legacyRow(7103, 1, 7103, boot.Add(time.Minute), "/runtime/workspaces/abc/tree/bin/engine")
	_, err = judgeLegacy(t, boot, escaped)
	requireLegacyRefusal(t, "a process of this user at a managed workspace after an apparent reboot", "managed workspace", err)
	unowned := legacyRow(legacyLeader.PID, 1, legacyLeader.Group, boot.Add(time.Minute), "/usr/bin/true")
	unowned.UID = -1
	_, err = judgeLegacy(t, boot, unowned)
	requireLegacyRefusal(t, "a recorded PID with an unreadable owner after an apparent reboot", "owner is unreadable", err)
	stale := legacyRow(7101, 1, 7101, boot.Add(-time.Minute), "/usr/bin/true")
	_, err = judgeLegacy(t, boot, stale)
	requireLegacyRefusal(t, "a live row born before the current boot", "before the current boot", err)
}

// A location that cannot be judged keeps the binding held, but is never reported
// as a checkout or workspace process: Darwin records the executable as it was
// spelled at exec, so a process launched by a relative path has no location.
func TestLegacyOwnerProofNamesAnUnresolvableLocationApart(t *testing.T) {
	during := legacyBoot.Add(14*24*time.Hour + time.Hour)
	reboot := legacyBoot.Add(20 * 24 * time.Hour)
	const unresolved, located = "cannot be resolved", "managed workspace"
	for _, tc := range []struct {
		name       string
		boot, born time.Time
		exe, argv0 string
		want, not  string
	}{
		{"a relative executable", legacyBoot, during, "./bin/tool", "./bin/tool", unresolved, located},
		{"a relative executable with an absolute argv0", legacyBoot, during, "bin/tool", "/src/project/bin/tool", unresolved, located},
		{"a relative executable after an apparent reboot", reboot, reboot.Add(time.Minute), "./bin/tool", "./bin/tool", unresolved, located},
		{"a source executable", legacyBoot, during, "/src/project/bin/tool", "./bin/tool", located, unresolved},
		{"a workspace executable after an apparent reboot", reboot, reboot.Add(time.Minute), "/runtime/workspaces/abc/tree/bin/engine", "engine", located, unresolved},
	} {
		row := legacyRow(7200, 1, 7200, tc.born, tc.exe)
		row.Argv0 = tc.argv0
		_, err := judgeLegacy(t, tc.boot, row)
		requireLegacyRefusal(t, tc.name, tc.want, err)
		if !strings.Contains(err.Error(), "PID 7200 ") || strings.Contains(err.Error(), tc.not) {
			t.Fatalf("%s: refusal must name PID 7200 and not say %q: %v", tc.name, tc.not, err)
		}
		if tc.want == unresolved && !strings.Contains(err.Error(), strconv.Quote(tc.exe)) {
			t.Fatalf("%s: refusal does not quote the recorded executable %q: %v", tc.name, tc.exe, err)
		}
	}
	unreadable := legacyRow(7201, 1, 7201, during, "")
	unreadable.ReadError = errors.New("identity observation unavailable")
	census := recoveryCensus{table: procidentity.IndependentTable{Host: legacyHost, OperatorUID: legacyTestUID, Processes: []procidentity.NativeProcess{unreadable}}, boot: legacyBoot}
	_, err := judgeLegacyOwners(t.Context(), RecoveryObservation{}, []legacyDrain{legacyTestDrain()}, census, legacyRoots, legacyTestUID, func(int) (procidentity.Identity, error) {
		return procidentity.Identity{Exe: "tool", StartedAt: during}, nil
	})
	requireLegacyRefusal(t, "an unreadable row re-read to a relative executable", unresolved, err)
	if strings.Contains(err.Error(), located) {
		t.Fatalf("a re-read relative executable was reported as a location hit: %v", err)
	}
	if _, err := judgeLegacy(t, legacyBoot, legacyRow(7202, 1, 7202, legacyBoot.Add(time.Hour), "./bin/tool")); err != nil {
		t.Fatalf("a relative executable born before the run was attributed to it: %v", err)
	}
	t.Log("an unresolvable location stays held under its own reason; a real source or workspace location keeps its refusal")
}

func fencedReceipt(t *testing.T, evidence execproc.ProcessEvidence) []byte {
	t.Helper()
	raw, err := json.Marshal(evidence)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestFencedDrainRecoveryNeedsACompleteAbsenceCensus(t *testing.T) {
	drain := legacyTestDrain()
	raw := fencedReceipt(t, drain.evidence)
	during := legacyBoot.Add(15 * 24 * time.Hour)
	unrelated := legacyRow(900, 1, 900, during, "/usr/bin/ssh")
	census := recoveryCensus{table: procidentity.IndependentTable{Host: legacyHost, OperatorUID: legacyTestUID, Processes: []procidentity.NativeProcess{unrelated}}, boot: legacyBoot}
	if ok, err := recoverFencedDrain("execution-1", "unknown", raw, census, false); err != nil || !ok {
		t.Fatalf("fenced drain with every owner absent was not recovered: %v", err)
	}
	t.Log("fenced unknown drain recovered by a complete absence census")

	live := census
	live.table.Processes = []procidentity.NativeProcess{legacyRow(legacyChild.PID, legacyLeader.PID, legacyChild.Group, mustParse(t, legacyChild.Birth), "/usr/bin/true")}
	if _, err := recoverFencedDrain("execution-1", "unknown", raw, live, false); !errors.Is(err, ErrBindingDrainUnproven) {
		t.Fatalf("an escaped live roster process was not refused: %v", err)
	}
	t.Log("fenced drain with a live roster process refused")

	kernel := census
	kernel.table.Processes = append([]procidentity.NativeProcess{{Process: execproc.ProcessIdentity{PID: 2, Birth: timefmt.Format(legacyBoot)}, UID: 0}}, unrelated)
	if ok, err := recoverFencedDrain("execution-1", "unknown", raw, kernel, false); err != nil || !ok {
		t.Fatalf("a kernel thread without birth or group blocked recovery: %v", err)
	}
	for name, row := range map[string]procidentity.NativeProcess{
		"groupless child of the leader": {Process: execproc.ProcessIdentity{PID: 7200, ParentPID: legacyLeader.PID, Birth: timefmt.Format(during)}, UID: legacyTestUID},
		"row without a birth":           {Process: execproc.ProcessIdentity{PID: 7201}, UID: legacyTestUID, ReadError: errors.New("unreadable")},
	} {
		blocked := census
		blocked.table.Processes = []procidentity.NativeProcess{row}
		if _, err := recoverFencedDrain("execution-1", "unknown", raw, blocked, false); !errors.Is(err, ErrBindingDrainUnproven) {
			t.Fatalf("a %s was left out of the topology: %v", name, err)
		}
	}
	t.Log("a kernel thread is left out of the topology; a groupless roster child or a row without a birth refuses")

	sticky := drain.evidence
	sticky.Reason = "observed process identity/census uncertain; identity_conflict=1"
	if _, err := recoverFencedDrain("execution-1", "unknown", fencedReceipt(t, sticky), census, false); !errors.Is(err, ErrBindingDrainUnproven) {
		t.Fatalf("a non-fence unknown reason was recovered: %v", err)
	}
	t.Log("a non-fence unknown reason stayed sticky")

	for _, reason := range []string{
		"observed process identity/census uncertain; sampler_fenced=1; post_join_sample_error=1; post_join_sample_error: boom; sampler_fenced: subscription stopped",
		"observed process identity/census uncertain; post_join_birth_mismatch=1; sampler_fenced=1; post_join_birth_mismatch: pid=1; sampler_fenced: subscription stopped",
		"observed process identity/census uncertain; sampler_fenced=1",
		"observed process identity/census uncertain; note sampler_fenced=1 in prose",
	} {
		mixed := drain.evidence
		mixed.Reason = reason
		if _, err := recoverFencedDrain("execution-1", "unknown", fencedReceipt(t, mixed), census, false); !errors.Is(err, ErrBindingDrainUnproven) {
			t.Fatalf("reason %q was recovered: %v", reason, err)
		}
	}
	outage := drain.evidence
	outage.Reason = "process census unavailable; outages=2; post_join_sample_unavailable=2; sampler_fenced=1; sampler_stale_result=1; post_join_sample_unavailable: snapshot; sampler_fenced: stopped; sampler_stale_result: late"
	if ok, err := recoverFencedDrain("execution-1", "unknown", fencedReceipt(t, outage), census, false); err != nil || !ok {
		t.Fatalf("a fence with only outages and stale results was not recovered: %v", err)
	}
	t.Log("a sticky key beside the fence, a truncated key list and prose mentions refuse; fence, outage and stale-result keys alone recover")

	if _, err := recoverFencedDrain("execution-1", "running", nil, census, false); !errors.Is(err, ErrBindingDrainUnproven) {
		t.Fatalf("a running row without a receipt was recovered: %v", err)
	}
	if _, err := recoverFencedDrain("execution-1", "unknown", []byte(`{"nonce":"execution-1","extra":1}`), census, false); !errors.Is(err, ErrBindingDrainUnproven) {
		t.Fatalf("an undecodable receipt was recovered: %v", err)
	}

	boot := legacyBoot.Add(20 * 24 * time.Hour)
	rebooted := recoveryCensus{table: procidentity.IndependentTable{Host: legacyHost, OperatorUID: legacyTestUID,
		Processes: []procidentity.NativeProcess{legacyRow(legacyChild.PID, 1, legacyChild.Group, boot.Add(time.Minute), "/usr/bin/true")}}, boot: boot}
	if ok, err := recoverFencedDrain("execution-1", "unknown", raw, rebooted, true); err != nil || !ok {
		t.Fatalf("a post-boot reuse of the roster group blocked recovery after a reboot: %v", err)
	}
	t.Log("after a reboot, post-boot rows were dropped before recovery")

	drained := drain.evidence
	drained.DrainKnown, drained.Reason, drained.Owned = true, "", []execproc.ProcessIdentity{legacyLeader}
	if ok, err := recoverFencedDrain("execution-1", "drained", fencedReceipt(t, drained), live, false); err != nil || ok {
		t.Fatalf("an already drained row was not accepted unchanged: ok=%v %v", ok, err)
	}
}

func TestModernDrainRecoveryKeepsDispatcherHostEquality(t *testing.T) {
	identity := dispatcherIdentity{Binding: "fixture", PID: legacyRunner.PID, Birth: legacyRunner.Birth, UID: legacyTestUID, Host: legacyHost}
	other := daemonproto.ProcessHostIdentity{ScopeID: strings.Repeat("c", 64), BootID: strings.Repeat("b", 64)}
	if err := admitDispatcherAbsence(identity, procidentity.IndependentTable{Host: other, OperatorUID: legacyTestUID}); !errors.Is(err, ErrBindingOwnerUnproven) {
		t.Fatalf("a census on another host admitted a modern binding: %v", err)
	}
	t.Log("modern binding: a census on another host is refused before any drain recovery")
}

func mustParse(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := timefmt.Parse(value)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

// Only a confirmed recovery observation of the same lease that names the
// execution resolves its unknown drain.
func TestUnresolvedDrainPredicateNeedsAConfirmedObservation(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "authority.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO adhoc_execution_drains(execution_id,lease_token,runner_pid,runner_start_identity,phase,updated_at) VALUES('execution-1','lease-1',52327,'birth','unknown','now')`); err != nil {
		t.Fatal(err)
	}
	unresolved := func(strict bool) int {
		t.Helper()
		var count int
		if err := db.QueryRow(`SELECT count(*) FROM adhoc_execution_drains d WHERE ` + unresolvedDrainWhere(strict)).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	observe := func(id, lease, state, execution string) {
		t.Helper()
		payload := `{"value":{"recovered_drains":["` + execution + `"]}}`
		if _, err := db.Exec(`INSERT INTO adhoc_operations(operation_id,lease_token,run_id,attempt,generation,kind,request_digest,payload,state,created_at) VALUES(?,?,'run',1,1,?,'digest',CAST(? AS BLOB),?,'now')`,
			id, lease, recoveryObservationKind, payload, state); err != nil {
			t.Fatal(err)
		}
	}
	if unresolved(false) != 1 {
		t.Fatal("an unknown drain without an observation was resolved")
	}
	for _, tc := range []struct{ id, lease, state, execution string }{
		{"pending", "lease-1", "pending", "execution-1"},
		{"uncertain", "lease-1", "uncertain", "execution-1"},
		{"refused", "lease-1", "refused", "execution-1"},
		{"other-lease", "lease-2", "confirmed", "execution-1"},
		{"other-execution", "lease-1", "confirmed", "execution-2"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			observe(tc.id, tc.lease, tc.state, tc.execution)
			count := unresolved(false)
			if _, err := db.ExecContext(t.Context(), `DELETE FROM adhoc_operations WHERE operation_id=?`, tc.id); err != nil {
				t.Fatal(err)
			}
			if count != 1 {
				t.Fatalf("%s observation resolved the drain", tc.id)
			}
		})
	}
	observe("confirmed", "lease-1", "confirmed", "execution-1")
	if unresolved(false) != 0 {
		t.Fatal("a confirmed observation naming the execution did not resolve the drain")
	}

	if _, err := db.ExecContext(t.Context(), `INSERT INTO adhoc_execution_drains
		(execution_id,lease_token,runner_pid,runner_start_identity,phase,updated_at)
		VALUES('execution-2','lease-1',52327,'birth','not_started','now'),
		      ('execution-3','lease-1',52327,'birth','drained','now'),
		      ('execution-4','lease-1',52327,'birth','running','now')`); err != nil {
		t.Fatal(err)
	}
	if got := unresolved(false); got != 1 {
		t.Fatalf("want only the running drain unresolved, got %d unresolved", got)
	}
	if got := unresolved(true); got != 2 {
		t.Fatalf("strict mode must also count the raw not_started row, got %d unresolved", got)
	}
}

func TestRecoveryObservationIsNotARecordableIntent(t *testing.T) {
	for _, mode := range []Mode{Active, Acquiring, Settling, Recovery} {
		if admissible(mode, recoveryObservationKind) || admissible(mode, dispatcherIdentityKind) {
			t.Fatalf("mode %v admits a host-only evidence kind as an intent", mode)
		}
	}
	t.Log("recovery observations and dispatcher identities are host-written only")
}

// legacyExitingRow is an unrelated process of this user, born after the run and
// caught while exiting, as the independent census reports it.
func legacyExitingRow(pid int, birth time.Time) procidentity.NativeProcess {
	row := legacyRow(pid, 1, pid, birth, "")
	row.Identity = procidentity.Identity{}
	row.ReadError = &procidentity.ReadError{PID: pid, Op: "census identity", Err: errors.Join(procidentity.ErrProcessUnverifiable,
		&procidentity.ProcessStateError{PID: pid, Identity: procidentity.Identity{StartedAt: birth}, Kind: procidentity.ErrProcessExiting})}
	return row
}

func TestLegacyOwnerProofSettlesAnUnrelatedExitingProcess(t *testing.T) {
	during := legacyBoot.Add(15 * 24 * time.Hour)
	exiting := legacyExitingRow(7300, during)
	stillExiting := func(pid int) (procidentity.Identity, error) {
		return procidentity.Identity{}, stillExitingError(pid, during)
	}
	judge := func(settle func(context.Context, procidentity.NativeProcess) error, rows ...procidentity.NativeProcess) (int, error) {
		waits := 0
		census := recoveryCensus{table: procidentity.IndependentTable{Host: legacyHost, OperatorUID: legacyTestUID, Processes: rows}, boot: legacyBoot}
		if settle != nil {
			census.settleExit = func(ctx context.Context, row procidentity.NativeProcess) error {
				waits++
				return settle(ctx, row)
			}
		}
		_, err := judgeLegacyOwners(t.Context(), RecoveryObservation{}, []legacyDrain{legacyTestDrain()}, census, legacyRoots, legacyTestUID, stillExiting)
		return waits, err
	}
	answer := func(err error) func(context.Context, procidentity.NativeProcess) error {
		return func(_ context.Context, row procidentity.NativeProcess) error {
			if row.Process.PID != exiting.Process.PID || row.Process.Birth != exiting.Process.Birth {
				t.Fatalf("the exit wait was asked about another row: %+v", row.Process)
			}
			return err
		}
	}

	for _, settled := range []error{procidentity.ErrProcessExited, procidentity.ErrProcessGone} {
		if waits, err := judge(answer(settled), exiting); err != nil || waits != 1 {
			t.Fatalf("an unrelated exiting process that settled as %q blocked recovery after %d waits: %v", settled, waits, err)
		}
	}
	t.Log("an unrelated exiting process that finishes within the inspection bound is admitted as exited or gone")

	for name, unsettled := range map[string]error{
		"still exiting at the bound": errors.Join(stillExitingError(7300, during), context.DeadlineExceeded),
		"unverifiable":               procidentity.ErrProcessUnverifiable,
		"reported live":              nil,
	} {
		waits, err := judge(answer(unsettled), exiting)
		requireLegacyRefusal(t, "an exiting process "+name, "is unreadable", err)
		if waits != 1 {
			t.Fatalf("%s: want one exit wait, got %d", name, waits)
		}
	}
	_, err := judge(nil, exiting)
	requireLegacyRefusal(t, "an exiting process with no exit wait available", "is unreadable", err)

	// A fork that starts exiting while its exec is awaited settles the same way.
	fork := legacyRow(7303, 1, 7303, during, "")
	fork.Identity = procidentity.Identity{}
	fork.ReadError = &procidentity.ReadError{PID: 7303, Op: "census identity", Err: errors.Join(procidentity.ErrProcessUnverifiable,
		&procidentity.ProcessStateError{PID: 7303, Identity: procidentity.Identity{StartedAt: during}, Kind: procidentity.ErrProcessNotExec})}
	if !fork.PendingExec() {
		t.Fatal("the fixture fork is not a coherent pre-exec row")
	}
	launchd := procidentity.NativeProcess{Process: execproc.ProcessIdentity{PID: 1, Group: 1, Birth: timefmt.Format(legacyBoot)}, UID: 0}
	forked := func(settle error) error {
		census := recoveryCensus{table: procidentity.IndependentTable{Host: legacyHost, OperatorUID: legacyTestUID, Processes: []procidentity.NativeProcess{launchd, fork}}, boot: legacyBoot}
		census.resolveExec = func(context.Context, procidentity.NativeProcess) (procidentity.Identity, string, error) {
			return procidentity.Identity{}, "", stillExitingError(7303, during)
		}
		census.settleExit = func(context.Context, procidentity.NativeProcess) error { return settle }
		_, err := judgeLegacyOwners(t.Context(), RecoveryObservation{}, []legacyDrain{legacyTestDrain()}, census, legacyRoots, legacyTestUID, legacyReprobe)
		return err
	}
	if err := forked(procidentity.ErrProcessExited); err != nil {
		t.Fatalf("an unrelated fork that exited while its exec was awaited blocked recovery: %v", err)
	}
	requireLegacyRefusal(t, "a fork still exiting at the bound", "is unreadable", forked(errors.Join(stillExitingError(7303, during), context.DeadlineExceeded)))

	// The wait never reaches a row the run may own: a recorded group or PID
	// refuses on presence, whatever its exit state later becomes.
	never := func(context.Context, procidentity.NativeProcess) error {
		t.Fatal("an exit wait ran for a row in a recorded group or at a recorded PID")
		return procidentity.ErrProcessGone
	}
	grouped := legacyExitingRow(7301, during)
	grouped.Process.Group = legacyLeader.Group
	_, err = judge(never, grouped)
	requireLegacyRefusal(t, "an exiting process in a recorded group", "recorded process group", err)
	recorded := legacyExitingRow(legacyChild.PID, mustParse(t, legacyChild.Birth))
	recorded.Process.Group = 7302
	_, err = judge(never, recorded)
	requireLegacyRefusal(t, "an exiting process at a recorded PID", "recorded PID", err)
}

func stillExitingError(pid int, birth time.Time) error {
	return &procidentity.ProcessStateError{PID: pid, Identity: procidentity.Identity{StartedAt: birth}, Kind: procidentity.ErrProcessExiting}
}

// A pre-exec row is admitted only on a clean image read placed outside the
// roots; the judge never trusts a path that arrives with an error or cannot be
// placed.
func TestLegacyOwnerProofNeedsACleanAbsoluteImageForANeverExecRow(t *testing.T) {
	during := legacyBoot.Add(15 * 24 * time.Hour)
	fork := legacyRow(7400, 1, 7400, during, "")
	fork.Identity = procidentity.Identity{}
	fork.ReadError = &procidentity.ReadError{PID: 7400, Op: "census identity", Err: errors.Join(procidentity.ErrProcessUnverifiable,
		&procidentity.ProcessStateError{PID: 7400, Identity: procidentity.Identity{StartedAt: during}, Kind: procidentity.ErrProcessNotExec})}
	if !fork.PendingExec() {
		t.Fatal("the fixture fork is not a coherent pre-exec row")
	}
	launchd := procidentity.NativeProcess{Process: execproc.ProcessIdentity{PID: 1, Group: 1, Birth: timefmt.Format(legacyBoot)}, UID: 0}
	judge := func(image string, imageErr error, rows ...procidentity.NativeProcess) error {
		census := recoveryCensus{table: procidentity.IndependentTable{Host: legacyHost, OperatorUID: legacyTestUID, Processes: append([]procidentity.NativeProcess{launchd}, rows...)}, boot: legacyBoot}
		census.resolveExec = func(context.Context, procidentity.NativeProcess) (procidentity.Identity, string, error) {
			return procidentity.Identity{}, "", procidentity.ErrProcessUnverifiable
		}
		census.resolveImage = func(_ context.Context, row procidentity.NativeProcess) (string, error) {
			if row.Process.PID != fork.Process.PID {
				t.Fatalf("an image was read for PID %d", row.Process.PID)
			}
			return image, imageErr
		}
		_, err := judgeLegacyOwners(t.Context(), RecoveryObservation{}, []legacyDrain{legacyTestDrain()}, census, legacyRoots, legacyTestUID, legacyReprobe)
		return err
	}
	if err := judge("/usr/bin/ssh", nil, fork); err != nil {
		t.Fatalf("a never-exec row with an image outside the roots was refused: %v", err)
	}
	requireLegacyRefusal(t, "an image in the source checkout", "managed workspace", judge("/src/project/bin/server", nil, fork))
	requireLegacyRefusal(t, "an image in a managed workspace", "managed workspace", judge("/runtime/workspaces/abc/tree/bin/engine", nil, fork))
	requireLegacyRefusal(t, "a relative image", "cannot be resolved", judge("bin/server", nil, fork))
	requireLegacyRefusal(t, "an empty image", "cannot be resolved", judge("", nil, fork))
	requireLegacyRefusal(t, "a failed image read that still carried a path", "is unreadable", judge("/usr/bin/ssh", procidentity.ErrProcessUnverifiable, fork))

	// Recorded ancestry is judged first: no image, however harmless, clears it.
	child := fork
	child.Process.ParentPID = 7401
	parent := legacyRow(7401, 1, legacyLeader.Group, during, "/usr/bin/ssh")
	census := recoveryCensus{table: procidentity.IndependentTable{Host: legacyHost, OperatorUID: legacyTestUID, Processes: []procidentity.NativeProcess{launchd, child, parent}}, boot: legacyBoot}
	census.resolveImage = func(context.Context, procidentity.NativeProcess) (string, error) {
		t.Fatal("an image was read for a fork whose parent is in a recorded group")
		return "/usr/bin/ssh", nil
	}
	_, err := judgeLegacyOwners(t.Context(), RecoveryObservation{}, []legacyDrain{legacyTestDrain()}, census, legacyRoots, legacyTestUID, legacyReprobe)
	requireLegacyRefusal(t, "a never-exec fork of a process in a recorded group", "pre-exec descendant", err)
}

// The waiver covers only an unambiguous later occupant outside all recorded
// groups. It must not convert uncertainty into positive drain evidence.
func TestAuditedDrainBirthConflict(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	d := legacyTestDrain()
	if _, err = db.Exec(`CREATE TABLE adhoc_execution_drains (execution_id,runner_pid,runner_start_identity,phase,drain_receipt,lease_token);
 INSERT INTO adhoc_execution_drains VALUES(?,?,?,?,?,'')`, d.execution, d.runner.PID, d.runner.Birth, d.phase, fencedReceipt(t, d.evidence)); err != nil {
		t.Fatal(err)
	}
	birth := mustParse(t, legacyChild.Birth)
	later := legacyRow(legacyChild.PID, 1, 9000, birth.Add(time.Hour), "/usr/bin/true")
	unreadable := later
	unreadable.ReadError = procidentity.ErrProcessUnverifiable
	for _, tc := range []struct {
		name string
		rows []procidentity.NativeProcess
		ok   bool
	}{
		{"later", []procidentity.NativeProcess{later}, true},
		{"unreadable", []procidentity.NativeProcess{unreadable}, false},
		{"clock skew", []procidentity.NativeProcess{legacyRow(legacyChild.PID, 1, 9000, birth.Add(time.Second), "/usr/bin/true")}, false},
		{"recorded group", []procidentity.NativeProcess{later, legacyRow(9999, 1, legacyChild.Group, birth, "/usr/bin/true")}, false},
		{"runner", []procidentity.NativeProcess{later, {Process: legacyRunner}}, false},
		{"live leader", []procidentity.NativeProcess{later, {Process: legacyLeader}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ids, e := (&Store{db: db}).auditedDrains(t.Context(), Grant{}, recoveryCensus{table: procidentity.IndependentTable{Processes: tc.rows}})
			if tc.ok && (e != nil || len(ids) != 1 || ids[0] != d.execution) || !tc.ok && !errors.Is(e, ErrBindingDrainUnproven) {
				t.Fatalf("waived %v: %v", ids, e)
			}
		})
	}
}
