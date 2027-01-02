// Package workflowstate specifies plugin-owned workflow start mapping,
// guarded state entry and completion. Providers may add behavior above this floor.
//
// This package contains fixtures and a conformance driver, not an implementation
// of either rule. Its neutral definition types keep the contract stdlib-only:
// consumers translate them into their own validated definitions. In particular,
// vendoring this package does not pull in core/process or testing/flag machinery.
// Adapters may implement CapabilityProvider to declare canonical-only status
// storage and support for work logs and agent counters. An undeclared adapter
// retains FullCapabilities. Selection belongs to the suite, never the adapter:
// unsupported stores must report zero deltas; history, timestamps and ownership
// are always checked. Completion RecordedState always names the persisted process
// position, read from the literal status or a separately stored state cursor.
// Canonical-only completion Status follows this definition-derived precedence:
//   - State.StatusProjection, then State.StorageProjection (storage-only metadata).
//   - Exact canonical entry names: claimed, needs_design, design_ready,
//     ready_for_implementation, in_progress retain their status.
//   - For nonterminals: executor_action=design maps to needs_design; any other
//     executor action maps to in_progress; a claimable state's ClaimTarget maps
//     to claimed; a design_review gate's From/To maps to design_ready /
//     ready_for_implementation (first matching Gates binding, in declaration order).
//   - TerminalKind success/failure maps to completed/cancelled. Terminal roles
//     exclude executor, claim-target, gate and initial/claimable-entry inference.
//   - A remaining nonterminal initial or claimable entry state maps to todo.
//
// A defined state without a role must declare StorageProjection; it is a fixture
// error otherwise. Unknown source sentinels remain unchanged to test refusal.
// Literal-status providers ignore StorageProjection; it never changes routing.
// RecordedState always retains the exact persisted process position. Start,
// entry and dependency expectations remain unchanged; no capability skips a case.
//
// Its external-consumer test materializes a separate module from text fixtures,
// checking formatting, dependency isolation and passing/broken conformance runs.
package workflowstate

// DefinitionRef selects the canonical lifecycle or a literal custom definition.
// Exactly one of Canonical, Inline and ProjectCopy is set. Canonical names are read through
// sdlc-contract.Read by the provider, using its normal loader and validator.
type DefinitionRef struct {
	Canonical   string
	Inline      *Definition
	ProjectCopy *CanonicalProjectCopy
}

// CanonicalProjectCopy installs a lifecycle copy at tier 1 with names-only gates.
type CanonicalProjectCopy struct {
	Canonical, Name string
	Execution       map[string]ExecutionSettings
}
type ExecutionSettings struct {
	Engine, Model string
	Options       map[string]string
}

// Definition preserves state declaration order and transition target order.
// It is fixture data, not a process engine or a validated runtime definition.
type Definition struct {
	Name                 string
	Initial              string
	States               []State
	Transitions          []Transition
	UniversalTransitions []string
	Preconditions        []Binding
	// Gates uses Binding.Check as the gate name, e.g. design_review.
	Gates []Binding
}

type State struct {
	Name             string
	StatusProjection string
	// StorageProjection declares only the canonical persisted status. It has no
	// execution-route semantics: literal-status providers MUST ignore it.
	// Canonical-only providers use it when StatusProjection is empty.
	StorageProjection string
	ExecutorAction    string
	Claimable         bool
	ClaimTarget       string
	Terminal          bool
	TerminalKind      string
	TerminalOrder     int
}

type Transition struct {
	From string
	To   []string
}
type Binding struct{ From, To, Check string }

// From distinguishes omitted, null, empty and nonempty wire fields.
type From struct {
	Present bool
	Value   *string
}

// Operation.Kind is start, entry, progress, approve, transition, complete, or complete_dependency. Producer is
// service, worker, or lifecycle for entry. For start, adhoc_review_crash
// seeds a settled review crash after pending publication and requests fresh
// ad hoc recovery on the unchanged block without a caller-supplied cursor.
// approve seeds a real approved review;
// it is fixture setup between observations, not a simulated review engine.
type Operation struct {
	Kind            string
	DependencyID    string
	Producer        string
	From            From
	State           string
	Status          string
	RecordedState   *string
	TargetStatus    *string
	Actor           string
	ReleaseApproval *ApprovalPair
	FreshTask       bool // fixture setup: create another task with the scenario's initial status
}

// ApprovalPair carries one action's operator attribution.
type ApprovalPair struct {
	ApprovedBy string
	Reason     string
}

// Scenario contains inputs only. Claimed asks the adapter to claim as its
// producer's real identity, normalized to "owner" in observations.
// Dependency is a direct blocking prerequisite; ID is a fixture label.
type Dependency struct{ ID, Status string }

type Scenario struct {
	Dependencies     []Dependency
	Definition       DefinitionRef
	RequestedProcess string
	InitialStatus    string
	ReleaseStatus    string
	Claimed          bool
	DesignHistory    bool
	AuditedClear     bool
	Operations       []Operation
}

// Counts measure per-operation evaluations, not storage audit row counts.
// Storage and Execution count selection of the respective real evaluators;
// Release and Design count execution of the named predicates.
type Counts struct{ Storage, Execution, Release, Design int }

// Result contains plugin-owned observations only. Code is empty on admission;
// direct service invalid errors normalize to INVALID. Wire codes are unchanged.
// Owner is normalized to "owner" when it still matches the fixture's claimant.
// Echo is only a wire entry acknowledgment; service entry has no echo.
// RecordedState is the persisted process position for completion observations,
// including refusals and retries. Literal-status providers read it from Status;
// canonical-only providers read their separately persisted process-state cursor.
// Other operations leave it empty; their existing StartState/entry checks apply.
type Result struct {
	Code, ErrorKind, Reason, Message      string
	StartState, Source, ProcessName, Echo string
	Status, Owner                         string
	RecordedState                         string
	Counts                                Counts
	Completion                            *CompletionEffects
	ReleaseApproval                       *ApprovalPair
}

// CompletionEffects are measured per operation; retries/refusals have zero deltas.
type CompletionEffects struct {
	Candidates, LegalEntryStates          []string
	HistoryDelta, WorkDelta, CounterDelta int
	Completed, Unchanged                  bool
}

type Observation struct{ Steps []Result }

// Expectation masks belong to the runner, never to the provider adapter.
type Expectation struct {
	Result          Result
	CheckCounts     bool
	MessageContains []string
}

type Case struct {
	ID, Why     string
	SourceTests []string
	Scenario    Scenario
	Want        []Expectation
}

// Adapter materializes real provider fixtures and observes actual rule results.
// It receives neither case IDs nor expected answers. Setup failures are fatal,
// rather than manufactured business refusals. Subtests must remain sequential.
type Adapter interface {
	Observe(ConformanceT, Scenario) Observation
}

type ConformanceT interface {
	Helper()
	Run(string, func(ConformanceT)) bool
	Errorf(string, ...any)
	Fatalf(string, ...any)
}

// Capabilities declares observable persistence supported by a provider. Omitting
// CapabilityProvider preserves FullCapabilities; a declared zero value means
// literal statuses, no work log and no agent counter.
type Capabilities struct {
	// CanonicalOnlyStatus projects completion Status from the matching inline
	// definition using the structural precedence in this package's documentation.
	// RecordedState always retains the literal state.
	CanonicalOnlyStatus bool
	// WorkLog and AgentCounter require unit deltas on first successful completion.
	// When false, zero deltas are required instead, including on success.
	WorkLog      bool
	AgentCounter bool
}

// CapabilityProvider is optional; Adapter and RunConformance remain unchanged.
type CapabilityProvider interface {
	WorkflowStateCapabilities() Capabilities
}

// FullCapabilities describes the historical conformance expectations.
func FullCapabilities() Capabilities {
	return Capabilities{WorkLog: true, AgentCounter: true}
}
