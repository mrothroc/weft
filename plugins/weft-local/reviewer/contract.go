// Package reviewer defines the V1 JSON exchange for a single reviewer.
// A release and a workflow transition share the codec but have disjoint scopes.
package reviewer

const (
	Approved         = "APPROVED"
	NeedsRevision    = "NEEDS_REVISION"
	Rejected         = "REJECTED"
	StructuralPassed = "STRUCTURAL_PRECONDITION_PASSED"
	NoVerdict        = "NO_VERDICT"
)

// Request field order is canonical for Digest. See testdata for both wire examples.
type Request struct {
	Version      int      `json:"version"`
	InputID      string   `json:"input_id,omitempty"`
	ProjectID    string   `json:"project_id"`
	ReleaseID    string   `json:"release_id,omitempty"`
	Run          *Run     `json:"run,omitempty"`
	BaseRef      string   `json:"base_ref"`
	HeadCommit   string   `json:"head_commit"`
	Root         string   `json:"root"`
	Roster       Roster   `json:"roster"`
	Guidance     string   `json:"guidance"`
	Focus        string   `json:"focus"`
	Reviewer     Reviewer `json:"reviewer"`
	PolicySHA256 string   `json:"policy_sha256"`
}

type Run struct {
	RunID        string `json:"run_id"`
	TaskID       string `json:"task_id"`
	From         string `json:"from"`
	To           string `json:"to"`
	BindingIndex int    `json:"binding_index"`
}

type Roster struct {
	TaskIDs []string `json:"task_ids"`
	Files   []File   `json:"files"`
}

type File struct {
	Path   string `json:"path"`
	Status string `json:"status"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

type Reviewer struct {
	ID             string   `json:"id"`
	TrustKind      string   `json:"trust_kind"`
	Owner          Provider `json:"owner"`
	Provider       Provider `json:"provider"`
	AdapterVersion string   `json:"adapter_version"`
	ConfigSHA256   string   `json:"config_sha256"`
	ReviewerID     string   `json:"reviewer_id,omitempty"`
	Model          string   `json:"model,omitempty"`
}

type Provider struct {
	PluginID        string `json:"plugin_id"`
	DiscoverySource string `json:"discovery_source"`
	Component       string `json:"component"`
}

type Response struct {
	Version      int       `json:"version"`
	InputID      string    `json:"input_id"`
	Disposition  string    `json:"disposition"`
	Findings     []Finding `json:"findings"`
	Summary      string    `json:"summary"`
	ReviewerID   string    `json:"reviewer_id"`
	TrustKind    string    `json:"trust_kind"`
	Model        string    `json:"model"`
	ReviewerKind string    `json:"reviewer_kind,omitempty"`
}

type Finding struct {
	Severity       string `json:"severity"`
	File           string `json:"file"`
	Message        string `json:"message"`
	Category       string `json:"category,omitempty"`
	Recommendation string `json:"recommendation,omitempty"`
	Line           int    `json:"line,omitempty"`
}

// Completion describes the whole exchange, including both capture streams.
type Completion int

const (
	Success Completion = iota + 1
	Timeout
	Canceled
	Crashed
	StartFailed
	ExitFailed
	Truncated
	ReadFailed
)

// Outcome contains a validated verdict or a bounded diagnostic.
type Outcome struct {
	Verdict *Response
	Reason  string
}

func (o Outcome) Retryable() bool { return o.Verdict == nil }
