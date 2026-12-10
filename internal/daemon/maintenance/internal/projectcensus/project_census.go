package projectcensus

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"wefthq.dev/weft/core/execproc"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/procidentity"
)

// ProjectLaunch is retained native owner/observed-launch evidence, not request
// data. SourceIdentity is the physical inventoried source, never cwd or a runtime
// index. A caller must obtain these records through their existing storage owner.
// Names/argv only add the KB 8f5ba284 refusal; they never grant identity or
// foreignness. Expiry and a caller's foreign flag are not evidence.
type ProjectLaunch launchFields

// ExecutableIdentities is implemented by the existing executable/cache owner.
// It is native composition evidence and cannot be supplied through the protocol.
type ExecutableIdentities interface {
	Matches(context.Context, string) (bool, error)
}

// ProjectCensusRequest binds native owner history and a read-only executable
// inventory. Neither a caller-selected name nor an argv prefix grants identity.
type ProjectCensusRequest = RequestFields[ExecutableIdentities, ProjectLaunch]

type launchFields = struct {
	SourceIdentity, Role, Executable string
	Host                             public.ProcessHostIdentity
	Evidence                         execproc.ProcessEvidence
	Facts                            execproc.ProcessFinishFacts
}

// RequestFields preserves the facade's own named types at the package boundary.
type RequestFields[I ExecutableIdentities, L ~launchFields] struct {
	Executables    I
	SourceIdentity string
	ProjectRoot    string
	Coordinator    procidentity.NativeProcess
	Host           public.ProcessHostIdentity
	Launches       []L
}

func Adapt[I ExecutableIdentities, L ~launchFields](r RequestFields[I, L]) ProjectCensusRequest {
	c := ProjectCensusRequest{
		Executables: r.Executables, SourceIdentity: r.SourceIdentity, ProjectRoot: r.ProjectRoot,
		Coordinator: r.Coordinator, Host: r.Host,
	}
	if r.Launches != nil {
		c.Launches = make([]ProjectLaunch, len(r.Launches))
		for i, launch := range r.Launches {
			c.Launches[i] = ProjectLaunch(launch)
		}
	}
	return c
}

func Unproven() error {
	return projectCensusAttribute(public.MaintenanceError("CONFLICT", "maintenance_quiescence_unproven", public.MethodMaintenanceSessionBegin, "", ""), projectCensusSite(), procidentity.NativeProcess{UID: -1}, -1)
}

func CheckWithCapture(ctx context.Context, r ProjectCensusRequest, capture func(context.Context) (procidentity.IndependentTable, error)) error {
	return checkProjectQuiescence(ctx, r, capture)
}

func checkProjectQuiescence(ctx context.Context, r ProjectCensusRequest, capture func(context.Context) (procidentity.IndependentTable, error)) error {
	ctx, cancel := context.WithTimeout(ctx, execproc.CLIWaitDelay)
	defer cancel()
	table, err := capture(ctx)
	if err != nil || ctx.Err() != nil {
		return Unproven()
	}
	err = classifyProjectTableContext(ctx, r, table)
	if ctx.Err() != nil {
		return Unproven()
	}
	return err
}
func projectRole(role string) bool {
	switch role {
	case "cli", "daemon", "scheduler", "worker", "mcp", "provider", "engine", "adhoc", "launcher", "detached":
		return true
	default:
		return false
	}
}
func coherentNative(row procidentity.NativeProcess) bool {
	return row.ReadError == nil && coherentExecutable(row)
}
func coherentExecutable(row procidentity.NativeProcess) bool {
	born, err := timefmt.Parse(row.Process.Birth)
	return row.UID >= 0 && err == nil && row.Process.PID > 0 && row.Process.Group > 0 && filepath.IsAbs(row.Identity.Exe) && row.Identity.StartedAt.Equal(born)
}
func sameNative(a, b procidentity.NativeProcess) bool {
	return a.UID == b.UID && a.Process.PID == b.Process.PID && a.Process.Birth == b.Process.Birth && a.Identity.Exe == b.Identity.Exe && a.Process.Group == b.Process.Group
}
func Classify(r ProjectCensusRequest, table procidentity.IndependentTable) error {
	return classifyProjectTableContext(context.Background(), r, table)
}
func classifyProjectTableContext(ctx context.Context, r ProjectCensusRequest, table procidentity.IndependentTable) (refusal error) {
	observed := r.Coordinator
	defer func() {
		if refusal != nil {
			var cause *Cause
			if errors.As(refusal, &cause) {
				refusal = projectCensusAttribute(refusal, cause.site, observed, table.OperatorUID)
			}
		}
	}()

	if r.SourceIdentity == "" || r.Host != table.Host || !public.ValidLifecycleDigest(r.Host.ScopeID) || !public.ValidLifecycleDigest(r.Host.BootID) || !coherentNative(r.Coordinator) {
		return Unproven()
	}
	rows := make(map[int]procidentity.NativeProcess, len(table.Processes))
	topology := make([]execproc.ProcessIdentity, 0, len(table.Processes))
	binaryRows := make(map[int]procidentity.NativeProcess)
	seen := make(map[int]bool)
	foreignUID := make(map[int]bool)
	for _, row := range table.Processes {
		observed = row
		if row.Process.PID <= 0 || seen[row.Process.PID] || row.UID < 0 || table.OperatorUID < 0 {
			return Unproven()
		}
		seen[row.Process.PID] = true
		// Keep full verified topology for ancestry, even across an OS-user
		// boundary. Foreignness of a parent does not erase a child's ancestry.
		if born, err := timefmt.Parse(row.Process.Birth); err == nil && !born.IsZero() && row.Process.Group > 0 {
			topology = append(topology, row.Process)
		}
		if coherentExecutable(row) {
			binaryRows[row.Process.PID] = row
		}
		// OS ownership is classified once, before project/launch bindings.
		if row.UID != table.OperatorUID {
			foreignUID[row.Process.PID] = true
			continue
		}
		if !coherentNative(row) {
			return projectUnprovenPID(row.Process.PID)
		}
		if _, duplicate := rows[row.Process.PID]; duplicate {
			return Unproven()
		}
		rows[row.Process.PID] = row
	}
	observed = r.Coordinator
	self, ok := rows[r.Coordinator.Process.PID]
	if !ok || !sameNative(self, r.Coordinator) {
		return Unproven()
	}
	positive := make(map[int]bool)
	var roots []execproc.ProcessIdentity
	if r.Executables != nil {
		owner, ok := r.Executables.(interface {
			CensusBinaryNames(context.Context, string) ([]string, error)
			CensusLocations(context.Context, string) (func(context.Context, string) (bool, error), error)
		})
		if !ok {
			return Unproven()
		}
		names, err := owner.CensusBinaryNames(ctx, r.ProjectRoot)
		if err != nil || len(names) == 0 {
			return Unproven()
		}
		contains, err := owner.CensusLocations(ctx, r.ProjectRoot)
		if err != nil || contains == nil {
			return Unproven()
		}
		match := r.Executables.Matches
		if inventory, ok := r.Executables.(interface {
			CensusMatcher() func(context.Context, string) (bool, error)
		}); ok {
			match = inventory.CensusMatcher()
		}
		for pid, row := range binaryRows {
			observed = row
			known, err := match(ctx, row.Identity.Exe)
			if err != nil {
				if foreignUID[pid] {
					continue
				}
				if known {
					return projectUnprovenPID(pid)
				}
				absent, candidate := projectMatcherFailure(err, row.Identity.Exe)
				if !absent || !candidate {
					return projectUnprovenPID(pid)
				}
				if err := projectRefuseDeletedName(pid, row.Identity.Exe, row.Argv0, names); err != nil {
					return err
				}
				if err := projectRefuseDeletedLocation(ctx, pid, row.Identity.Exe, row.Argv0, contains); err != nil {
					return err
				}
				continue
			}
			if known {
				positive[pid] = true
				roots = append(roots, row.Process)
			}
		}
		observed = procidentity.NativeProcess{UID: -1}
		if err := projectCensusAncestry(roots, topology, positive); err != nil {
			return Unproven()
		}
	}

	sources := make(map[int]string)
	for _, launch := range r.Launches {
		e := launch.Evidence
		observed = procidentity.NativeProcess{Process: e.Leader, UID: -1}
		if row, ok := rows[e.Leader.PID]; ok {
			observed = row
		}
		if launch.SourceIdentity == "" || launch.Host != r.Host || !projectRole(launch.Role) || !filepath.IsAbs(launch.Executable) || e.NotStarted || e.Nonce == "" || e.Leader.PID <= 1 || e.Leader.Nonce != e.Nonce || len(e.Owned) == 0 {
			return Unproven()
		}
		anchor := false
		seen := make(map[int]bool)
		for _, id := range e.Owned {
			observed = procidentity.NativeProcess{Process: id, UID: -1}
			if row, ok := rows[id.PID]; ok {
				observed = row
			}
			if id.PID <= 1 || id.Group <= 0 || id.Birth == "" || id.Nonce != e.Nonce || seen[id.PID] {
				return Unproven()
			}
			seen[id.PID] = true
			if id.PID == e.Leader.PID {
				if id.Birth != e.Leader.Birth || id.Group != e.Leader.Group {
					return Unproven()
				}
				anchor = true
			}
			if row, present := rows[id.PID]; present {
				if row.Process.Birth != id.Birth || id.PID == e.Leader.PID && row.Identity.Exe != launch.Executable {
					return Unproven()
				}
				if source, bound := sources[id.PID]; bound && source != launch.SourceIdentity {
					return Unproven()
				}
				sources[id.PID] = launch.SourceIdentity
			}
		}
		if !anchor {
			return Unproven()
		}
		if _, present := rows[e.Leader.PID]; !present && !foreignUID[e.Leader.PID] {
			// A short roster, a missing leader or a Finished label is not a drain.
			recovered, _, err := execproc.RecoverProcessEvidence(e, launch.Facts, topology, nil)
			if err != nil || !recovered.DrainKnown {
				return Unproven()
			}
		}
	}
	// Full parent topology propagates a verified launch binding, including group
	// changes. A detached/reparented row needs its own retained identity binding.
	for changed := true; changed; {
		changed = false
		for pid, row := range rows {
			observed = row
			parent, known := sources[row.Process.ParentPID]
			if !known {
				continue
			}
			if current, bound := sources[pid]; bound {
				if current != parent {
					return Unproven()
				}
				continue
			}
			sources[pid] = parent
			changed = true
		}
	}
	for pid := range rows {
		observed = rows[pid]
		if pid == r.Coordinator.Process.PID {
			continue
		}
		source, bound := sources[pid]
		if source == r.SourceIdentity || !bound && (r.Executables == nil || positive[pid]) {
			return projectUnprovenPID(pid)
		}
	}
	return nil
}

func projectUnprovenPID(pid int) (result error) {
	site := projectCensusSite()
	defer func() {
		result = projectCensusAttribute(result, site, procidentity.NativeProcess{Process: execproc.ProcessIdentity{PID: pid}, UID: -1}, -1)
	}()

	refused := public.MaintenanceError("CONFLICT", "maintenance_quiescence_unproven", public.MethodMaintenanceSessionBegin, "", "")
	if pid > 0 {
		refused.Message += " pid=" + strconv.Itoa(pid)
	}
	return refused
}
func projectMatcherFailure(err error, path string) (absent, candidate bool) {
	var origin interface{ MissingCensusExecutable() string }
	candidate = errors.As(err, &origin) && origin.MissingCensusExecutable() == path
	return errors.Is(err, fs.ErrNotExist), candidate
}
func projectExecutableBasename(recorded string) string {
	if recorded == "" {
		return ""
	}
	return filepath.Base(recorded)
}
func projectNameMatches(base string, names []string) bool {
	ascii := func(s string) bool { return strings.IndexFunc(s, func(r rune) bool { return r > 127 }) < 0 }
	for _, name := range names {
		if base == name || ascii(base) && ascii(name) && strings.EqualFold(base, name) {
			return true
		}
	}
	return false
}
func projectDeletedNameHit(exe, argv0 string, names []string) bool {
	for index, path := range []string{exe, argv0} {
		base := projectExecutableBasename(path)
		if projectNameMatches(base, names) {
			return true
		}
		if index == 0 && runtime.GOOS == "linux" && strings.HasSuffix(base, " (deleted)") && projectNameMatches(strings.TrimSuffix(base, " (deleted)"), names) {
			return true
		}
	}
	return false
}

// Names only return an owned refusal: never foreignness, identity or admission.
func projectRefuseDeletedName(pid int, exe, argv0 string, names []string) error {
	if projectDeletedNameHit(exe, argv0, names) {
		return projectUnprovenPID(pid)
	}
	return nil
}
func projectRefuseDeletedLocation(ctx context.Context, pid int, exe, argv0 string, contains func(context.Context, string) (bool, error)) error {
	if hit, err := procidentity.ExecutableLocationHit(ctx, exe, argv0, true, contains); err != nil || hit {
		return projectUnprovenPID(pid)
	}
	return nil
}
func projectCensusAncestry(roots, topology []execproc.ProcessIdentity, positive map[int]bool) error {
	ancestry, err := procidentity.VerifiedCensusAncestry(roots, topology)
	if err != nil {
		return err
	}
	for pid := range ancestry {
		positive[pid] = true
	}
	return nil
}

// The exact source return site identifies the branch without maintaining a
// second classifier or exposing a capture hook. No path/argv/raw ReadError is
// copied into the diagnostic. Global failures have explicitly unknown rows.
type Cause struct {
	site     string
	row      execproc.ProcessIdentity
	uidClass string
}

func (e *Cause) Error() string {
	return "branch=" + e.site + " pid=" + strconv.Itoa(e.row.PID) + " birth=" + e.row.Birth + " ppid=" + strconv.Itoa(e.row.ParentPID) + " group=" + strconv.Itoa(e.row.Group) + " uid_class=" + e.uidClass
}

type projectCensusRefusal struct{ refusal, cause error }

func AttachRefusal(refusal, cause error) error { return &projectCensusRefusal{refusal, cause} }

func (e *projectCensusRefusal) Error() string   { return e.refusal.Error() }
func (e *projectCensusRefusal) Unwrap() []error { return []error{e.refusal, e.cause} }
func projectCensusSite() string {
	pc, file, line, ok := runtime.Caller(2)
	if !ok {
		return "unknown"
	}
	name := runtime.FuncForPC(pc).Name()
	name = name[strings.LastIndex(name, ".")+1:]
	return name + "@" + filepath.Base(file) + ":" + strconv.Itoa(line)
}
func projectCensusAttribute(refusal error, site string, row procidentity.NativeProcess, uid int64) error {
	var protocol interface{ ErrorKind() string }
	if !errors.As(refusal, &protocol) {
		return refusal
	}
	// Keep the original public object ahead of the new local cause.
	var publicError *transport.ProtocolError
	if !errors.As(refusal, &publicError) {
		return refusal
	}
	class := "unknown"
	if row.UID >= 0 && uid >= 0 {
		class = "other"
		if row.UID == uid {
			class = "same"
		}
	}
	return &projectCensusRefusal{publicError, &os.PathError{Op: "census/" + site, Path: "<redacted>", Err: &Cause{site: site, row: row.Process, uidClass: class}}}
}

func MatcherFailure(err error, path string) (bool, bool) { return projectMatcherFailure(err, path) }
func DeletedNameHit(exe, argv0 string, names []string) bool {
	return projectDeletedNameHit(exe, argv0, names)
}
func CoherentNative(row procidentity.NativeProcess) bool { return coherentNative(row) }
func Ancestry(roots, topology []execproc.ProcessIdentity, positive map[int]bool) error {
	return projectCensusAncestry(roots, topology, positive)
}
func UnprovenPID(pid int) error { return projectUnprovenPID(pid) }
func Attribute(refusal error, site string, row procidentity.NativeProcess, uid int64) error {
	return projectCensusAttribute(refusal, site, row, uid)
}
