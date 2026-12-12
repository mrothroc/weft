package worker

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
)

func TestParkedAffinity(t *testing.T) {
	lease := &executor.TaskLease{TaskID: "task"}
	lease.CapturePark = true
	w := WorkflowRunner{managedWorkspace: true, stageBaseline: lease}
	c := executor.RunStateContext{Subject: executor.RunStateSubject{TaskRef: "task"}}
	a, _ := w.stagePortabilityScope(c, "first", "codex", "codex", "principal")
	b, _ := w.stagePortabilityScope(c, "second", "codex", "codex", "principal")
	if a != b {
		t.Fatal("managed native session stranded in original worktree")
	}
	for _, adapter := range []string{"pi", "codex"} {
		lease.CapturePark = adapter != "codex"
		a, _ := w.stagePortabilityScope(c, "first", adapter, adapter, "principal")
		b, _ := w.stagePortabilityScope(c, "second", adapter, adapter, "principal")
		if a == b {
			t.Fatal("unexpected portable session", adapter)
		}
	}
	if checkParkedSession(executor.AffinitySession{Principal: "p", Engine: "pi", SessionID: "id", AdapterVersion: "v", PortabilityScope: "scope", SettingsDigest: "s"}, &executor.StageExecution{Engine: "pi", Adapter: "pi"}, "p", "scope") == nil {
		t.Fatal("missing retained locator accepted")
	}
}

type parkedStore struct {
	executor.RunStateStore
	c                executor.RunStateContext
	state            executor.RunState
	fault            string
	imports, applies int
}

func (s *parkedStore) ExecutionContext(context.Context) (executor.RunStateContext, error) {
	return s.c, nil
}
func (s *parkedStore) Load(_ context.Context, id string) (executor.RunState, error) {
	if s.fault == "missing" || id != s.state.RunID {
		return executor.RunState{}, executor.ErrRunStateNotFound
	}
	return s.state, nil
}
func (s *parkedStore) Apply(_ context.Context, revision uint64, m executor.RunStateMutation) (executor.RunStateReceipt, error) {
	s.applies++
	if m.Kind != "begin_visit" || revision != 1 {
		return executor.RunStateReceipt{}, executor.ErrContinuityBindingMismatch
	}
	return executor.RunStateReceipt{RunID: s.c.Run.RunID, Revision: 2}, nil
}
func (s *parkedStore) Import(_ context.Context, r executor.ImportRequest) (executor.RunStateReceipt, error) {
	s.imports++
	digest := executor.RunStateImportDigest(r)
	s.state = executor.RunState{RunID: r.TargetRunID, Context: s.c, Revision: 1, ImportedFrom: r.SourceRunID, ImportedRevision: r.SourceRevision, ImportDigest: digest, AffinitySessions: s.state.AffinitySessions}
	receipt := executor.RunStateReceipt{RunID: r.TargetRunID, Revision: 1, Digest: digest}
	switch s.fault {
	case "receipt":
		receipt.Digest = "different"
	case "target":
		receipt.RunID = r.SourceRunID
	case "revision":
		receipt.Revision++
	case "source":
		s.state.ImportedRevision++
	case "author":
		s.state.Context.AuthorRef = "different"
	case "visit":
		s.state.StageVisits = []executor.RunStateVisit{{Status: "complete"}}
	case "provenance":
		s.state.ImportedOutputs = []executor.ImportedOutput{{}}
	}
	return receipt, nil
}
func parkedLease() executor.TaskLease {
	run := fixtureRun("token", "gen")
	run.PredecessorRunID = "prior"
	raw := `process: {name: demo, version: "1"}
initial: work
states:
 - {name: work, executor_action: work}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: work, to: [done]}
`
	p := &executor.ParkedStart{SourceRunID: "prior", TargetRunID: run.RunID, TaskID: "task", DecisionID: "d", DecisionType: "answer", Cursor: "work", Origin: "work", DefinitionSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(raw))), Transfer: executor.ParkContext, SourceRevision: 7, SourceAuthor: "principal", AuthorizationDigest: strings.Repeat("b", 64)}
	return executor.TaskLease{Run: run, ExecutionID: "exec", LeaseToken: "token", LeaseGeneration: "gen", TaskID: "task", CapturePark: true, ParkedStart: p, RequiredEngine: "codex", Workflow: &executor.WorkflowSpec{ProcessName: "demo", StartState: "work", ProcessYAML: raw}, Contract: executor.TaskContract{ExecutionSettingsVersion: 1, ExecutorDefaults: executor.ExecutionSettingsSnapshot{"codex": {Adapter: "codex", Model: "model"}}}, ResumeDecisions: []executor.ResumeDecision{{ID: "d", DecisionType: "answer", Question: "go?", Answer: "yes\nΩ"}}}
}
func TestImportParked(t *testing.T) {
	for _, fault := range []string{"", "receipt", "target", "revision", "source", "author", "visit", "missing", "wrong actor", "provenance", "fresh", "no anchor", "principal", "scope", "engine", "empty", "independent"} {
		t.Run("case_"+fault, func(t *testing.T) {
			l := parkedLease()
			c := executor.RunStateContext{Run: l.Run, ExecutionID: l.ExecutionID, ScopeID: "scope", Subject: executor.RunStateSubject{TaskRef: "task", Owner: "provider", Store: "store"}, Workflow: executor.RunStateWorkflow{Name: "demo", Version: "1", SHA256: l.ParkedStart.DefinitionSHA256}, AuthorRef: "principal"}
			s := &parkedStore{c: c, fault: fault}
			w := WorkflowRunner{runStates: s, stageBaseline: &l, managedWorkspace: true, finalizer: executor.NewRunFinalizer(t.Context(), executor.RunFinalizerConfig{Lease: l}), engineFactory: func(string) (executor.RuntimeEngine, error) { return &rrStubEngine{}, nil }}
			scope, _ := w.stagePortabilityScope(c, "before", "codex", "codex", c.AuthorRef)
			prior := executor.AffinitySession{SessionID: "exact", Engine: "codex", Principal: "principal", AdapterVersion: "native", Model: "model", SettingsDigest: strings.Repeat("c", 64), PortabilityScope: scope}
			settings := &process.ExecutionSettings{SessionAffinity: "work", Options: map[string]string{"effort": "high"}}
			switch fault {
			case "principal":
				prior.Principal = "other"
			case "scope":
				prior.PortabilityScope = "old"
			case "engine":
				prior.Engine = "other"
			case "empty":
				prior.SessionID = ""
			case "independent":
				settings.IndependentOf = "work"
			case "wrong actor":
				l.ParkedStart.SourceAuthor = "different"
			case "provenance", "fresh":
				l.ParkedStart.SourceAuthor = "different"
				l.ParkedStart.Transfer = executor.ParkProvenance
				settings.SessionAffinity = ""
			}
			if fault != "no anchor" && settings.SessionAffinity != "" {
				s.state.AffinitySessions = map[string]executor.AffinitySession{"work": prior}
			}
			def := &process.ProcessDefinition{Name: "demo", Version: "1", States: map[string]process.State{"work": {Execution: settings}}}
			err := w.importParked(t.Context(), &l, def)
			if fault == "wrong actor" && s.imports != 0 {
				t.Fatal("cross-author import")
			}
			if fault == "missing" && !w.stateStarted {
				t.Fatal("missing import may fall through to init")
			}
			if err == nil {
				stageLease := l
				_, _, stop, _, stageErr := w.resolveStage(t.Context(), &stageLease, &executor.Workspace{RootDir: "after"}, def, "work")
				if stop != nil {
					stop()
				}
				err = stageErr
				if err == nil {
					session := stageLease.StageExecution.Session
					if stageLease.Contract.ExecutorOptions["effort"] != "high" || session == nil || fault == "" && (session.Resume == nil || session.Resume.SessionID != "exact") || fault == "fresh" && session.Resume != nil {
						t.Fatal("wrong resumed stage", session)
					}
				}
			}
			wantSuccess := fault == "" || fault == "fresh"
			if (err == nil) != wantSuccess || !wantSuccess && s.applies > 0 || wantSuccess && (s.imports != 1 || s.applies != 1) {
				t.Fatalf("unexpected handoff result err=%v imports=%d writes=%d", err, s.imports, s.applies)
			}
		})
	}
}

func TestManagedParkedAdmission(t *testing.T) {
	f := newManagedResumeFixture(t)
	resumeCommit(t, f.ws.RootDir, "parked")
	ref, err := executor.CaptureWorkspaceResult(t.Context(), f.ws, f.ws.ManagedIdentity.Lease)
	if err != nil {
		t.Fatal(err)
	}
	l := parkedLease()
	l.ParkedStart.Result = *ref
	l.Run.PredecessorRunID = f.ws.RunID
	l.ParkedStart.SourceRunID = f.ws.RunID
	l.Contract = executor.TaskContract{}
	l.ParkedStart.Transfer = executor.ParkLegacy
	l.ParkedStart.SourceRevision = 0
	l.ParkedStart.SourceAuthor = ""
	if _, err := parkedFactory(&rrStubProvisioner{}, &l); err == nil {
		t.Fatal("unmanaged factory accepted")
	}
	factory, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: filepath.Join(t.TempDir(), "managed"), SourceRoot: f.ws.RepoURL})
	if err != nil {
		t.Fatal(err)
	}
	provider, err := parkedFactory(factory, &l)
	if err != nil {
		t.Fatal(err)
	}
	scoped, err := provider.(executor.LeaseWorkspaceProvisioner).ScopeManagedLease(l.Run.Lease, time.Minute, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	ws, err := scoped.Provision(t.Context(), executor.ProvisionOptsFromLease(l))
	if err != nil {
		t.Fatal(err)
	}
	def, err := process.ParseProcessYAML([]byte(l.Workflow.ProcessYAML))
	if err != nil {
		t.Fatal(err)
	}
	w := WorkflowRunner{managedWorkspace: true}
	check := func() error { return w.admitParked(t.Context(), &l, ws, def, "work", executor.ExecutionLegacy) }
	if err := check(); err != nil {
		t.Fatal(err)
	}
	ws.ManagedIdentity.BaseCommit = ref.BaseCommit
	if check() == nil {
		t.Fatal("wrong base accepted")
	}
	ws.ManagedIdentity.BaseCommit = ref.HeadCommit
	resumeCommit(t, ws.RootDir, "drift")
	if check() == nil {
		t.Fatal("advanced successor accepted")
	}

	resumeGit(t, ws.RootDir, "restore", "--source="+ref.HeadCommit, "--staged", "--worktree", ".")
	resumeGit(t, ws.RootDir, "update-ref", "HEAD", ref.HeadCommit)
	if err := check(); err != nil {
		t.Fatal(err)
	}
	resumeGit(t, ws.RootDir, "update-ref", "-d", ref.Branch)
	if check() == nil {
		t.Fatal("deleted source accepted after allocation")
	}
}

func TestContinuationFeedback(t *testing.T) {
	l := parkedLease()
	l.TaskSpec = json.RawMessage(`{"title":"work"}`)
	projected := injectResumeDecisions(&l)
	injectRevisionIntoLease(projected, 1, "check", nil, nil, nil, "retry", nil)
	var spec struct {
		Decisions []struct{ Question, Answer string } `json:"resume_decisions"`
	}
	if json.Unmarshal(projected.TaskSpec, &spec) != nil || len(spec.Decisions) != 1 || spec.Decisions[0].Question != "go?" || spec.Decisions[0].Answer != "yes\nΩ" || strings.Contains(string(l.TaskSpec), "yes") {
		t.Fatal("decision lost or mutated", string(projected.TaskSpec))
	}
}
