package maintenance

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/maintenance/internal/projectcensus"

	"wefthq.dev/weft/core/execproc"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/procidentity"
)

func projectCensusFixture() (ProjectCensusRequest, procidentity.IndependentTable) {
	born := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	self := procidentity.NativeProcess{Process: execproc.ProcessIdentity{PID: 101, ParentPID: 1, Group: 101, Birth: timefmt.Format(born)}, Identity: procidentity.Identity{StartedAt: born, Exe: "/fixture/host"}}
	host := public.ProcessHostIdentity{ScopeID: public.MaintenanceBytesDigest([]byte("host")), BootID: public.MaintenanceBytesDigest([]byte("boot"))}
	return ProjectCensusRequest{SourceIdentity: "project-source", Coordinator: self, Host: host}, procidentity.IndependentTable{Host: host, Processes: []procidentity.NativeProcess{self}}
}
func projectLiveRow() procidentity.NativeProcess {
	born := time.Date(2026, 1, 2, 3, 4, 6, 0, time.UTC)
	return procidentity.NativeProcess{Process: execproc.ProcessIdentity{PID: 102, ParentPID: 1, Group: 102, Birth: timefmt.Format(born)}, Identity: procidentity.Identity{StartedAt: born, Exe: "/fixture/runner"}}
}
func projectLaunch(row procidentity.NativeProcess, host public.ProcessHostIdentity, source, role string) ProjectLaunch {
	leader := row.Process
	leader.Nonce = "launch"
	return ProjectLaunch{SourceIdentity: source, Role: role, Host: host, Executable: row.Identity.Exe, Evidence: execproc.ProcessEvidence{Nonce: "launch", Leader: leader, Owned: []execproc.ProcessIdentity{leader}}}
}
func requireProjectRefusal(t *testing.T, err error) {
	t.Helper()
	var p *transport.ProtocolError
	if !errors.As(err, &p) || p.Code != "CONFLICT" || p.ErrorKind() != "maintenance_quiescence_unproven" {
		t.Fatalf("expected typed quiescence refusal, got %v", err)
	}
	var cause *os.PathError
	if !errors.As(err, &cause) || !strings.HasPrefix(cause.Op, "census/") {
		t.Fatal("quiescence refusal missing attributable cause", err)
	}
}
func TestM0ProjectCensusRoles(t *testing.T) {
	for _, role := range []string{"cli", "daemon", "scheduler", "worker", "mcp", "provider", "engine", "adhoc", "launcher", "detached"} {
		t.Run(role, func(t *testing.T) {
			r, table := projectCensusFixture()
			row := projectLiveRow()
			table.Processes = append(table.Processes, row)
			r.Launches = []ProjectLaunch{projectLaunch(row, r.Host, r.SourceIdentity, role)}
			requireProjectRefusal(t, projectcensus.Classify(censusRequest(r), table))
			r.Launches[0].SourceIdentity = "verified-other-source"
			if err := projectcensus.Classify(censusRequest(r), table); err != nil {
				t.Fatal("supported role was not classified from native owner evidence", err)
			}
		})
	}
}
func TestM0ProjectCensusAcrossRuntimeRoots(t *testing.T) {
	r, table := projectCensusFixture()
	row := projectLiveRow()
	table.Processes = append(table.Processes, row)
	// No runtime index is supplied: an independently visible, unbound process
	// obstructs even when its runtime directory is outside the selected root.
	requireProjectRefusal(t, projectcensus.Classify(censusRequest(r), table))
}
func TestM0ProjectCensusUnknownRefuses(t *testing.T) {
	for _, name := range []string{"unknown", "reused", "host", "boot", "missing-self", "duplicate", "launch-gap", "unjoined", "short-roster", "scope-error"} {
		t.Run(name, func(t *testing.T) {
			r, table := projectCensusFixture()
			row := projectLiveRow()
			launch := projectLaunch(row, r.Host, "other-source", "engine")
			table.Processes = append(table.Processes, row)
			r.Launches = []ProjectLaunch{launch}
			switch name {
			case "unknown":
				r.Launches = nil
			case "reused":
				r.Launches[0].Evidence.Leader.Birth = "different-birth"
			case "host":
				r.Launches[0].Host.ScopeID = "other"
			case "boot":
				table.Host.BootID = "other"
			case "missing-self":
				table.Processes = table.Processes[1:]
			case "duplicate":
				table.Processes = append(table.Processes, row)
			case "launch-gap":
				r.Launches[0].Evidence.Leader = execproc.ProcessIdentity{}
			case "unjoined":
				table.Processes = table.Processes[:1]
				r.Launches[0].SourceIdentity = r.SourceIdentity
			case "short-roster":
				r.Launches[0].Evidence.Owned = nil
			case "scope-error":
				r.Launches[0].Role = "unknown-role"
			}
			requireProjectRefusal(t, projectcensus.Classify(censusRequest(r), table))
		})
	}
}
func TestM0ProjectCensusForeignControl(t *testing.T) {
	r, table := projectCensusFixture()
	row := projectLiveRow()
	table.Processes = append(table.Processes, row)
	r.Launches = []ProjectLaunch{projectLaunch(row, r.Host, "verified-other-source", "engine")}
	if err := projectcensus.Classify(censusRequest(r), table); err != nil {
		t.Fatal(err)
	}
	// A descendant cannot be declared foreign by process-group membership alone.
	child := row
	child.Process.PID = 103
	child.Process.ParentPID = 102
	child.Process.Group = 103
	table.Processes = append(table.Processes, child)
	if err := projectcensus.Classify(censusRequest(r), table); err != nil {
		t.Fatal(err)
	}
}
func TestM0ProjectCensusNativeFailureRefuses(t *testing.T) {
	r, _ := projectCensusFixture()
	err := projectcensus.CheckWithCapture(context.Background(), censusRequest(r), func(context.Context) (procidentity.IndependentTable, error) {
		return procidentity.IndependentTable{}, errors.New("native table unavailable")
	})
	requireProjectRefusal(t, err)
}

func TestM0ProjectCensusRetainedDrain(t *testing.T) {
	r, table := projectCensusFixture()
	launch := projectLaunch(projectLiveRow(), r.Host, r.SourceIdentity, "engine")
	launch.Evidence.Joined = true
	launch.Facts = execproc.ProcessFinishFacts{Uncertainty: "none"}
	r.Launches = []ProjectLaunch{launch}
	if err := projectcensus.Classify(censusRequest(r), table); err != nil {
		t.Fatal("complete independent absence did not discharge joined history", err)
	}
	r.Launches[0].Facts.Uncertainty = "sticky"
	requireProjectRefusal(t, projectcensus.Classify(censusRequest(r), table))
}

// Old test inventories gain the complete read-only evidence ports here, without
// changing their source files or weakening the production completeness rule.
func (p policyExecutableSet) CensusBinaryNames(context.Context, string) ([]string, error) {
	return []string{"host-image", "test-component"}, nil
}
func (p policyExecutableSet) CensusLocations(context.Context, string) (func(context.Context, string) (bool, error), error) {
	return func(context.Context, string) (bool, error) { return false, nil }, nil
}
func (c *censusMatcherCounter) CensusBinaryNames(context.Context, string) ([]string, error) {
	return []string{"host", "test-component"}, nil
}
func (c *censusMatcherCounter) CensusLocations(context.Context, string) (func(context.Context, string) (bool, error), error) {
	return func(context.Context, string) (bool, error) { return false, nil }, nil
}

type projectMissingFixture struct {
	path  string
	cause error
}

func (e *projectMissingFixture) Error() string                   { return e.cause.Error() }
func (e *projectMissingFixture) Unwrap() error                   { return e.cause }
func (e *projectMissingFixture) MissingCensusExecutable() string { return e.path }

type projectViewFixture struct {
	known       bool
	calls       int
	target      string
	locations   map[string]bool
	locationErr error
	nameErr     error
	emptyNames  bool
}

func (v *projectViewFixture) Matches(_ context.Context, path string) (bool, error) {
	if path != v.target {
		return true, nil
	}
	return v.known, &projectMissingFixture{path, os.ErrNotExist}
}
func (v *projectViewFixture) CensusMatcher() func(context.Context, string) (bool, error) {
	return v.Matches
}
func (v *projectViewFixture) CensusBinaryNames(context.Context, string) ([]string, error) {
	if v.emptyNames {
		return nil, v.nameErr
	}
	return []string{"host", "weft-component"}, v.nameErr
}
func (v *projectViewFixture) CensusLocations(context.Context, string) (func(context.Context, string) (bool, error), error) {
	return func(_ context.Context, path string) (bool, error) { v.calls++; return v.locations[path], v.locationErr }, nil
}
func projectCompleteFixture() (ProjectCensusRequest, procidentity.IndependentTable, *projectViewFixture) {
	r, table := projectCensusFixture()
	r.Coordinator.Argv0 = r.Coordinator.Identity.Exe
	table.Processes[0] = r.Coordinator
	row := projectLiveRow()
	row.Argv0 = "/outside/ordinary"
	table.Processes = append(table.Processes, row)
	view := &projectViewFixture{target: row.Identity.Exe}
	r.Executables = view
	return r, table, view
}
func TestProjectCensusErrorDecisions(t *testing.T) {
	t.Run("origin", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "missing-host")
		_, err := os.Stat(path)
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		absent, candidate := projectcensus.MatcherFailure(err, path)
		if !absent || candidate {
			t.Fatal("non-candidate ENOENT lost provenance", absent, candidate)
		}
		absent, candidate = projectcensus.MatcherFailure(&projectMissingFixture{path, err}, path)
		if !absent || !candidate {
			t.Fatal("candidate ENOENT lost provenance")
		}
	})
	t.Run("errno", func(t *testing.T) {
		path, err := projectErrnoProbe(t, os.Chmod)
		if !projectDeniedProceed(t, err) {
			return
		}
		absent, candidate := projectcensus.MatcherFailure(&projectMissingFixture{path, err}, path)
		if absent || !candidate {
			t.Fatal("EACCES misclassified as ENOENT", absent, candidate)
		}
	})
}
func TestProjectCensusKnownBeforeLocation(t *testing.T) {
	r, table, view := projectCompleteFixture()
	view.known = true
	view.locationErr = errors.New("independent location uncertainty")
	requireProjectRefusal(t, projectcensus.Classify(censusRequest(r), table))
	if view.calls != 0 {
		t.Fatal("remembered positive reached missing-location branch", view.calls)
	}
}
func TestProjectCensusDeletedForeignContinues(t *testing.T) {
	r, table, view := projectCompleteFixture()
	if err := projectcensus.Classify(censusRequest(r), table); err != nil {
		t.Fatal("deleted ordinary executable refused", err)
	}
	if view.calls != 2 {
		t.Fatal("eligible row skipped location inspection", view.calls)
	}
	table.Processes[1].Process.ParentPID = r.Coordinator.Process.PID
	requireProjectRefusal(t, projectcensus.Classify(censusRequest(r), table))
}
func TestProjectCensusAncestryPropagation(t *testing.T) {
	r, table, _ := projectCompleteFixture()
	child := table.Processes[1].Process
	child.ParentPID = r.Coordinator.Process.PID
	positive := map[int]bool{r.Coordinator.Process.PID: true}
	if err := projectcensus.Ancestry([]execproc.ProcessIdentity{r.Coordinator.Process}, []execproc.ProcessIdentity{r.Coordinator.Process, child}, positive); err != nil {
		t.Fatal(err)
	}
	if !positive[child.PID] {
		t.Fatal("deleted weft descendant accepted")
	}
}
func TestProjectCensusNameRefusalOnly(t *testing.T) {
	r, table, view := projectCompleteFixture()
	view.nameErr = errors.New("unresolved inventory")
	requireProjectRefusal(t, projectcensus.Classify(censusRequest(r), table))
	if view.calls != 0 {
		t.Fatal("unresolved names reached locations")
	}
	view.nameErr = nil
	table.Processes[1].Argv0 = "/outside/weft-component"
	requireProjectRefusal(t, projectcensus.Classify(censusRequest(r), table))
	if view.calls != 0 {
		t.Fatal("name hit reached location admission")
	}
	table.Processes[1].Argv0 = "/outside/ordinary"
	table.Processes[1].ReadError = procidentity.ErrProcessArgsUnavailable
	requireProjectRefusal(t, projectcensus.Classify(censusRequest(r), table))
}
func TestProjectCensusPublicPreconditionPID(t *testing.T) {
	p := public.MaintenanceRequest{OperationID: "current-operation"}
	p.Session.SessionID = "current-session"
	refusal := projectRebindCensusRefusal(public.MethodMaintenanceSessionBegin, p, projectcensus.UnprovenPID(912))
	if !strings.Contains(refusal.Message, "pid=912") {
		t.Fatal("public refusal lost pid=", refusal.Message)
	}
	raw, err := json.Marshal(refusal.Details)
	if err != nil {
		t.Fatal(err)
	}
	details, err := public.DecodeMaintenanceErrorDetails(refusal.Code, raw)
	if err != nil || details.OperationID != p.OperationID || details.SessionID != p.Session.SessionID || details.Method != public.MethodMaintenanceSessionBegin {
		t.Fatal("public correlation lost", details, err)
	}
	for _, message := range []string{"arbitrary pid=912", "maintenance_quiescence_unproven pid=-1", "maintenance_quiescence_unproven pid=0912"} {
		original := public.MaintenanceError("CONFLICT", "maintenance_quiescence_unproven", public.MethodMaintenanceSessionBegin, "", "")
		original.Message = message
		rebound := projectRebindCensusRefusal(public.MethodMaintenanceSessionBegin, p, original)
		if rebound.Message != "maintenance_quiescence_unproven" {
			t.Fatal("unowned census text preserved", rebound.Message)
		}
	}
}
func TestProjectCensusNameAcquisition(t *testing.T) {
	for _, tc := range []struct {
		name    string
		empty   bool
		err     error
		message string
	}{
		{"partial-error", false, errors.New("partial source"), "unresolved name inventory accepted"},
		{"nil-error", true, errors.New("unreadable source"), "unresolved name inventory accepted"},
		{"empty", true, nil, "empty name inventory accepted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, table, view := projectCompleteFixture()
			view.emptyNames = tc.empty
			view.nameErr = tc.err
			names, err := view.CensusBinaryNames(t.Context(), r.ProjectRoot)
			if (err != nil) != (tc.err != nil) || (len(names) == 0) != tc.empty {
				t.Fatal("invalid source fixture")
			}
			refusal := projectcensus.Classify(censusRequest(r), table)
			// Directly observe that the acquisition barrier precedes EVERY location call.
			if view.calls != 0 {
				t.Fatal(tc.message, "location calls", view.calls)
			}
			if refusal == nil {
				t.Fatal(tc.message)
			}
		})
	}
}

func TestProjectCensusDeletedResidualReplay(t *testing.T) {
	r, table, view := projectCompleteFixture()
	row := &table.Processes[1]
	row.Identity.Exe = "/old-unselected-cache/renamed-unlisted-child"
	row.Argv0 = "/outside/renamed-unlisted-argv"
	view.target = row.Identity.Exe
	names, err := view.CensusBinaryNames(t.Context(), r.ProjectRoot)
	if err != nil || projectcensus.DeletedNameHit(row.Identity.Exe, row.Argv0, names) {
		t.Fatal("residual has name evidence")
	}
	for _, path := range []string{row.Identity.Exe, row.Argv0} {
		contains, err := view.CensusLocations(t.Context(), r.ProjectRoot)
		if err != nil {
			t.Fatal(err)
		}
		if hit, err := contains(t.Context(), path); err != nil || hit {
			t.Fatal("residual has location evidence")
		}
	}
	view.calls = 0
	if err := projectcensus.Classify(censusRequest(r), table); err != nil {
		t.Fatal("renamed unlisted residual refused", err)
	}
	if view.calls != 2 {
		t.Fatal("residual bypassed both location checks")
	}
	row.Process.ParentPID = r.Coordinator.Process.PID
	positive := map[int]bool{r.Coordinator.Process.PID: true}
	if err := projectcensus.Ancestry([]execproc.ProcessIdentity{r.Coordinator.Process}, []execproc.ProcessIdentity{r.Coordinator.Process, row.Process}, positive); err != nil {
		t.Fatal(err)
	}
	if !positive[row.Process.PID] {
		t.Fatal("deleted weft descendant accepted")
	}
	requireProjectRefusal(t, projectcensus.Classify(censusRequest(r), table))
}

func TestProjectCensusDeletedChildOfWeft(t *testing.T) {
	table, err := procidentity.CaptureIndependentTable(t.Context())
	if err != nil {
		t.Fatalf("BLOCKED: native replay capture unavailable: %v", err)
	}
	var self procidentity.NativeProcess
	for _, row := range table.Processes {
		if row.Process.PID == os.Getpid() {
			self = row
		}
	}
	if self.ReadError != nil || self.Process.PID == 0 {
		t.Fatalf("BLOCKED: native replay self unavailable: %+v", self)
	}
	source, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(t.TempDir(), "census-unlisted-distinct-child")
	directory, err := os.OpenRoot(filepath.Dir(binary))
	if err != nil {
		t.Fatal(err)
	}
	// The appended trailer excludes host-image identity; Apple platform copies cannot exec.
	if err = directory.WriteFile(filepath.Base(binary), append(data, []byte("\nweft-census-distinct-child\n")...), 0700); err != nil {
		t.Fatal(err)
	}
	if err = directory.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	child := projectCensusNativeChild(ctx, binary)
	input, err := child.StdinPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if err = child.Start(); err != nil {
		_ = input.Close()
		cancel()
		t.Fatal(err)
	}
	defer func() { _ = input.Close(); cancel(); _ = child.Wait() }()
	var target procidentity.NativeProcess
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		live, err := procidentity.CaptureIndependentTable(t.Context())
		if err != nil {
			t.Fatalf("BLOCKED: native replay readiness unavailable: %v", err)
		}
		for _, row := range live.Processes {
			if row.Process.PID == child.Process.Pid {
				target = row
			}
		}
		if target.Process.Zombie {
			t.Fatalf("native replay fixture died: %+v", target)
		}
		if target.ReadError == nil && target.Process.ParentPID == self.Process.PID && target.Process.Group == child.Process.Pid && target.Argv0 == binary {
			a, e1 := os.Stat(binary)
			b, e2 := os.Stat(target.Identity.Exe)
			if e1 == nil && e2 == nil && os.SameFile(a, b) {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !projectcensus.CoherentNative(target) || target.Process.ParentPID != self.Process.PID || target.Argv0 != binary || target.Process.Group != child.Process.Pid {
		t.Fatalf("native replay child not ready: %+v", target)
	}
	actual, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(actual) == sha256.Sum256(data) {
		t.Fatal("ancestry control shares host bytes")
	}
	if err = os.Remove(binary); err != nil {
		t.Fatal(err)
	}
	_, statErr := os.Stat(target.Identity.Exe)
	if !errors.Is(statErr, os.ErrNotExist) {
		t.Fatal("ancestry child not unlinked", statErr)
	}
	view := &projectViewFixture{target: target.Identity.Exe}
	names, err := view.CensusBinaryNames(t.Context(), "")
	if err != nil || projectcensus.DeletedNameHit(target.Identity.Exe, target.Argv0, names) {
		t.Fatal("ancestry control has name evidence")
	}
	contains, err := view.CensusLocations(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{target.Identity.Exe, target.Argv0} {
		if hit, err := contains(t.Context(), path); hit || err != nil {
			t.Fatal("ancestry control has location evidence")
		}
	}
	positive := map[int]bool{self.Process.PID: true}
	if err = projectcensus.Ancestry([]execproc.ProcessIdentity{self.Process}, []execproc.ProcessIdentity{self.Process, target.Process}, positive); err != nil {
		t.Fatal(err)
	}
	if !positive[target.Process.PID] {
		t.Fatal("deleted weft descendant accepted")
	}
	// Controlled TWO-row replay of real identities/topology, not a full-machine proof.
	replay := procidentity.IndependentTable{Host: table.Host, OperatorUID: table.OperatorUID, Processes: []procidentity.NativeProcess{self, target}}
	request := ProjectCensusRequest{SourceIdentity: "replay-source", Coordinator: self, Host: table.Host, Executables: view}
	requireProjectRefusal(t, projectcensus.Classify(censusRequest(request), replay))
	// Remove ONLY the parent edge: the documented renamed/unlisted residual is foreign.
	replay.Processes[1].Process.ParentPID = 0
	view.calls = 0
	if err = projectcensus.Classify(censusRequest(request), replay); err != nil {
		t.Fatal("renamed unlisted residual refused", err)
	}
	if view.calls != 2 {
		t.Fatal("ancestry replay omitted outside checks", view.calls)
	}
}

func TestScopedCensusCaptureOwnTree(t *testing.T) {
	r, table := projectCensusFixture()
	child := projectLiveRow()
	child.Process.ParentPID = r.Coordinator.Process.PID
	outside := projectLiveRow()
	outside.Process.PID = 103
	table.Processes = append(table.Processes, child, outside)
	got, err := scopeNativeTableForTest(table, r.Coordinator, []procidentity.NativeProcess{child})
	if err != nil || len(got.Processes) != 2 || got.Processes[1].Process.PID != child.Process.PID {
		t.Fatal("scope filter admitted foreign row", got, err)
	}
	if got.Host != table.Host || got.OperatorUID != table.OperatorUID || !reflect.DeepEqual(got.Processes, table.Processes[:2]) {
		t.Fatal("in-tree refusal evidence changed")
	}
}
func TestScopedCensusCaptureUnrelatedMissingParent(t *testing.T) {
	r, table := projectCensusFixture()
	outside := projectLiveRow()
	outside.Process.ParentPID = 999
	outside.ReadError = errors.New("native reparenting evidence")
	table.Processes = append(table.Processes, outside)
	captures, body := 0, 0
	classifier := &scopedClassifierProbe{}
	r.Executables = classifier
	err := projectcensus.CheckWithCapture(t.Context(), censusRequest(r), func(context.Context) (procidentity.IndependentTable, error) {
		captures++
		return scopeNativeTableForTest(table, r.Coordinator, nil)
	})
	if err == nil {
		body++
	}
	if err != nil || captures != 1 || classifier.calls != 1 || body != 1 {
		t.Fatal("unrelated missing parent blocked ordinary fixture", err)
	}
	got, err := scopeNativeTableForTest(table, r.Coordinator, nil)
	if err != nil || len(got.Processes) != 1 || !reflect.DeepEqual(got.Processes[0], r.Coordinator) {
		t.Fatal("unrelated missing parent blocked ordinary fixture", err)
	}
	// Incomplete ambient cycles are also outside this bounded observation.
	outside.Process.ParentPID = outside.Process.PID
	table.Processes[1] = outside
	if _, err = scopeNativeTableForTest(table, r.Coordinator, nil); err != nil {
		t.Fatal("unrelated missing parent blocked ordinary fixture", err)
	}
}
func TestScopedCensusCaptureRequiredMissingParent(t *testing.T) {
	r, table := projectCensusFixture()
	child := projectLiveRow()
	child.Process.ParentPID = 999
	table.Processes = append(table.Processes, child)
	body := 0
	_, err := scopeNativeTableForTest(table, r.Coordinator, []procidentity.NativeProcess{child})
	if err == nil {
		body++
	}
	if err == nil || !strings.Contains(err.Error(), "required fixture ancestry incomplete") || body != 0 {
		t.Fatal("required descendant with missing parent admitted", err)
	}
}
func TestScopedCensusCaptureRetainsRefusalEvidence(t *testing.T) {
	r, table := projectCensusFixture()
	child := projectLiveRow()
	child.Process.ParentPID = r.Coordinator.Process.PID
	child.ReadError = errors.New("process has not executed")
	table.Processes = append(table.Processes, child)
	got, err := scopeNativeTableForTest(table, r.Coordinator, nil)
	if err != nil || len(got.Processes) != 2 || !reflect.DeepEqual(got.Processes[1], child) {
		t.Fatal("in-tree refusal evidence changed", err)
	}
	requireProjectRefusal(t, projectcensus.Classify(censusRequest(r), got))
	child.Process.Birth = "invalid"
	table.Processes[1] = child
	if _, err = scopeNativeTableForTest(table, r.Coordinator, nil); err == nil {
		t.Fatal("malformed connected row admitted")
	}
}
func TestScopedCensusCaptureRejectsAnchorChange(t *testing.T) {
	for _, kind := range []string{"birth", "uid", "parent", "group", "duplicate", "missing", "older-child"} {
		t.Run(kind, func(t *testing.T) {
			r, table := projectCensusFixture()
			child := projectLiveRow()
			child.Process.ParentPID = r.Coordinator.Process.PID
			table.Processes = append(table.Processes, child)
			required := []procidentity.NativeProcess{child}
			switch kind {
			case "birth":
				table.Processes[1].Process.Birth = timefmt.Format(child.Identity.StartedAt.Add(time.Second))
			case "uid":
				table.Processes[1].UID++
			case "parent":
				table.Processes[1].Process.ParentPID = 1
			case "group":
				table.Processes[1].Process.Group++
			case "duplicate":
				table.Processes = append(table.Processes, child)
			case "missing":
				table.Processes = table.Processes[:1]
			case "older-child":
				table.Processes[1].Process.Birth = timefmt.Format(r.Coordinator.Identity.StartedAt.Add(-time.Second))
				required[0] = table.Processes[1]
			}
			if _, err := scopeNativeTableForTest(table, r.Coordinator, required); err == nil {
				t.Fatal("scope anchor change admitted", kind)
			}
		})
	}
}

func TestProjectCensusErrnoQualificationExistingTarget(t *testing.T) {
	calls := 0
	_, err := projectErrnoProbe(t, func(path string, _ os.FileMode) error {
		calls++
		if _, e := os.Stat(filepath.Join(path, "image")); e != nil {
			t.Fatal("errno fixture existing-target precondition failed", e)
		}
		return nil
	})
	spy := &projectPrerequisiteSpy{}
	body := 0
	if projectDeniedProceed(spy, err) {
		body++
	}
	if err != nil || calls != 1 || spy.skipped != "census EACCES: denied traversal prerequisite unavailable" || spy.failed || body != 0 {
		t.Fatal("existing-target bypass did not skip", err)
	}
	for _, proof := range []error{syscall.EACCES, syscall.EPERM, syscall.ENOENT, syscall.EIO} {
		spy = &projectPrerequisiteSpy{}
		entered := projectDeniedProceed(spy, proof)
		if errors.Is(proof, os.ErrPermission) {
			if !entered || spy.failed || spy.skipped != "" {
				t.Fatal("available EACCES qualification skipped")
			}
		} else if !spy.failed || spy.skipped != "" || entered {
			t.Fatal("unexpected EACCES setup error skipped")
		}
	}
}

type projectPrerequisiteActions interface {
	Skip(...any)
	Fatal(...any)
}
type projectPrerequisiteSpy struct {
	skipped string
	failed  bool
}

func (s *projectPrerequisiteSpy) Skip(args ...any) { s.skipped = fmt.Sprint(args...) }
func (s *projectPrerequisiteSpy) Fatal(...any)     { s.failed = true }
func projectDeniedProceed(t projectPrerequisiteActions, proof error) bool {
	if proof == nil {
		t.Skip("census EACCES: denied traversal prerequisite unavailable")
		return false
	}
	if !errors.Is(proof, os.ErrPermission) {
		t.Fatal(proof)
		return false
	}
	return true
}
func projectErrnoProbe(t *testing.T, chmod func(string, os.FileMode) error) (string, error) {
	t.Helper()
	parent := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(parent, "image")
	if err := os.WriteFile(path, []byte("owned errno image"), 0600); err != nil {
		t.Fatal("errno fixture existing-target precondition failed", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != "owned errno image" {
		t.Fatal("errno fixture existing-target precondition failed", err)
	}
	if _, err = os.Stat(path); err != nil {
		t.Fatal("errno fixture existing-target precondition failed", err)
	}
	if err = chmod(parent, 0000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if e := os.Chmod(parent, 0700); e != nil {
			t.Error("errno permission restoration", e)
		}
	})
	_, err = os.Stat(path)
	return path, err
}

func TestM0NativeCensusOwnChildComposition(t *testing.T) {
	command := projectCensusChildForRoot(t.Context(), "/fixture/test-binary", "/fixture/runtime")
	if command.Dir != "/fixture/runtime" || len(command.Args) != 4 || command.Args[1] != "-test.run=^TestM0ProjectCensusNativeChild$" {
		t.Fatal("native child convention drift")
	}

	_, here, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("own-child source unavailable")
	}
	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(filepath.Dir(here), "project_census_native_test.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "TestM0ProjectCensusAcrossRuntimeRootsNative" {
			continue
		}
		ast.Inspect(fn, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if ok {
				id, ok := call.Fun.(*ast.Ident)
				if ok && id.Name == "requireOwnChildRefusal" {
					found = true
				}
			}
			return true
		})
	}
	if !found {
		t.Fatal("own-child PID assertion missing")
	}
	// Pin helper argv/configuration parity without exporting its constructor.
	files := []string{"project_census_child_construction_test.go", "project_census_native_test.go"}
	for _, name := range files {
		raw, e := os.ReadFile(filepath.Join(filepath.Dir(here), name))
		if e != nil {
			t.Fatal(e)
		}
		text := string(raw)
		for _, operand := range []string{"-test.run=^TestM0ProjectCensusNativeChild$", "m0-native-child", "execproc.ConfigureCommand(child)"} {
			if !strings.Contains(text, operand) {
				t.Fatal("native child convention drift", name, operand)
			}
		}
	}
}

type scopedClassifierProbe struct {
	projectViewFixture
	calls int
}

func (p *scopedClassifierProbe) CensusBinaryNames(ctx context.Context, root string) ([]string, error) {
	p.calls++
	return p.projectViewFixture.CensusBinaryNames(ctx, root)
}

func TestScopedCensusCaptureReportsCause(t *testing.T) {
	r, table := projectCensusFixture()
	r.Coordinator.Process.PID = os.Getpid()
	table.Processes[0] = r.Coordinator
	r.Executables = &projectViewFixture{}
	for _, kind := range []string{"capture", "projection"} {
		t.Run(kind, func(t *testing.T) {
			required := []procidentity.NativeProcess{}
			if kind == "projection" {
				child := projectLiveRow()
				child.Process.ParentPID = 999
				required = append(required, child)
			}
			err := CheckScopedProjectQuiescenceForTest(t.Context(), r, func(context.Context) (procidentity.IndependentTable, error) {
				if kind == "capture" {
					return table, errors.New("fixture capture failed")
				}
				return table, nil
			}, required)
			var refusal *transport.ProtocolError
			if !errors.As(err, &refusal) || refusal.ErrorKind() != "maintenance_quiescence_unproven" {
				t.Fatal("scoped diagnostic changed typed refusal", err)
			}
			want := "fixture capture failed"
			if kind == "projection" {
				want = "required fixture anchor changed"
			}
			if !strings.Contains(err.Error(), want) || kind == "projection" && !strings.Contains(err.Error(), "rule 4:") {
				t.Fatal("scoped capture/projection cause lost", err)
			}
		})
	}
}

func TestProjectCensusAttributableRefusals(t *testing.T) {
	for _, kind := range []string{"coordinator", "topology", "incoherent", "matcher-known", "name-gate", "location-gate", "name-inventory", "positive-unbound", "capture"} {
		t.Run(kind, func(t *testing.T) {
			r, table, v := projectCompleteFixture()
			wantPID := 102
			switch kind {
			case "coordinator":
				r.Host.BootID = "different"
				wantPID = 0
			case "topology":
				table.Processes = append(table.Processes, table.Processes[1])
				wantPID = 0
			case "incoherent":
				table.Processes[1].ReadError = errors.New("secret not-exec /private/operator")
			case "matcher-known":
				v.known = true
			case "name-gate":
				table.Processes[1].Argv0 = "/secret/weft-component"
			case "location-gate":
				v.locations = map[string]bool{table.Processes[1].Identity.Exe: true}
			case "name-inventory":
				v.emptyNames = true
				wantPID = 0
			case "positive-unbound":
				r.Executables = nil
			case "capture":
				wantPID = 0
			}
			var err error
			if kind == "capture" {
				err = projectcensus.CheckWithCapture(t.Context(), censusRequest(r), func(context.Context) (procidentity.IndependentTable, error) {
					return table, errors.New("private capture detail")
				})
			} else {
				err = projectcensus.Classify(censusRequest(r), table)
			}
			requireProjectRefusal(t, err)
			var publicErr *transport.ProtocolError
			errors.As(err, &publicErr)
			want := "maintenance_quiescence_unproven"
			if wantPID != 0 {
				want += fmt.Sprintf(" pid=%d", wantPID)
			}
			if publicErr.Message != want || err.Error() != publicErr.Error() {
				t.Fatal("census cause changed public refusal", err)
			}
			var cause *os.PathError
			if !errors.As(err, &cause) || !strings.HasPrefix(cause.Op, "census/") || cause.Path != "<redacted>" {
				t.Fatal("census refusal cause missing", kind, err)
			}
			text := cause.Err.Error()
			if !strings.Contains(text, "branch="+strings.TrimPrefix(cause.Op, "census/")+" ") {
				t.Fatal("census refusal lost exact branch", text)
			}
			if !strings.Contains(text, "branch=") || !strings.Contains(text, "birth=") || !strings.Contains(text, "ppid=") || !strings.Contains(text, "group=") || !strings.Contains(text, "uid_class=") || strings.Contains(text, "/secret") || strings.Contains(text, "/private/operator") {
				t.Fatal("census cause missing redacted row/site", text)
			}
			if wantPID != 0 && (!strings.Contains(text, "pid=102") || !strings.Contains(text, table.Processes[1].Process.Birth) || !strings.Contains(text, "uid_class=same")) {
				t.Fatal("census cause lost captured row", text)
			}
		})
	}
}

type projectCauseMatcher struct{ projectViewFixture }

func (v *projectCauseMatcher) CensusMatcher() func(context.Context, string) (bool, error) {
	return func(ctx context.Context, path string) (bool, error) {
		if path == v.target {
			return false, syscall.EACCES
		}
		return true, nil
	}
}
func TestProjectCensusCauseBranchesAndRebinding(t *testing.T) {
	r, table, v := projectCompleteFixture()
	r.Executables = &projectCauseMatcher{*v}
	err := projectcensus.Classify(censusRequest(r), table)
	var cause *os.PathError
	if !errors.As(err, &cause) || !strings.Contains(cause.Err.Error(), "pid=102") {
		t.Fatal("matcher error cause lost row", err)
	}
	p := public.MaintenanceRequest{OperationID: "operation", Session: public.MaintenanceSession{SessionID: "session"}}
	rebound := projectCarryCensusCause(projectRebindCensusRefusal(public.MethodMaintenanceSessionBegin, p, err), err)
	var retained *os.PathError
	if !errors.As(rebound, &retained) || retained != cause {
		t.Fatal("public preflight dropped census cause")
	}
	// An ancestry verifier error has no unique obstructing row. Do not invent one.
	badRoot := table.Processes[0].Process
	badRoot.Birth = "different"
	if e := projectcensus.Ancestry([]execproc.ProcessIdentity{badRoot}, []execproc.ProcessIdentity{table.Processes[0].Process}, map[int]bool{}); e == nil {
		t.Fatal("ancestry error control failed")
	}
	for _, class := range []string{"same", "other", "unknown"} {
		row := table.Processes[1]
		uid := int64(0)
		if class == "other" {
			row.UID = 1
		}
		if class == "unknown" {
			row.UID = -1
		}
		typed := projectcensus.Attribute(projectcensus.Unproven(), "ancestry", row, uid)
		var observed *projectcensus.Cause
		if !errors.As(typed, &observed) || !strings.HasSuffix(observed.Error(), " uid_class="+class) {
			t.Fatal("census cause UID class lost", class, typed)
		}
	}
}

func TestM0ProjectCensusRefusesIncompatibleHostDerivations(t *testing.T) {
	r, table := projectCensusFixture()
	launch := projectLaunch(projectLiveRow(), r.Host, r.SourceIdentity, "engine")
	launch.Evidence.Joined = true
	launch.Facts = execproc.ProcessFinishFacts{Uncertainty: "none"}
	r.Launches = []ProjectLaunch{launch}
	if err := projectcensus.Classify(censusRequest(r), table); err != nil {
		t.Fatal("same-origin complete absence control failed", err)
	}

	versioned := r.Host
	const versionOnly = `{"derivation_version":2}`
	if err := json.Unmarshal([]byte(versionOnly), &versioned); err != nil {
		t.Fatal(err)
	}
	table.Host = versioned
	requireProjectRefusal(t, projectcensus.Classify(censusRequest(r), table))
	r.Host = versioned
	requireProjectRefusal(t, projectcensus.Classify(censusRequest(r), table))
	r.Launches[0].Host = versioned
	if err := projectcensus.Classify(censusRequest(r), table); err != nil {
		t.Fatal("same-version control with v2 failed", err)
	}
}
