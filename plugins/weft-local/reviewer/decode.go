package reviewer

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"wefthq.dev/weft/core/jsonstrict"
)

const maxBytes = 1 << 20

// The strict decoder checks spelling, types and duplicates. Compare the JSON
// values after re-encoding to catch missing required zeroes, explicit nulls
// and empty optional fields without maintaining a parallel presence schema.
// Object key order and whitespace are immaterial.
func decode(raw []byte, dst any) error {
	if err := jsonstrict.Decode(raw, dst, jsonstrict.WithMaxDepth(12), jsonstrict.WithMaxBytes(maxBytes)); err != nil {
		return err
	}
	encoded, err := json.Marshal(dst)
	if err != nil {
		return err
	}
	var original, roundTrip any
	if err := json.Unmarshal(raw, &original); err != nil {
		return err
	}
	if err := json.Unmarshal(encoded, &roundTrip); err != nil {
		return err
	}
	if !reflect.DeepEqual(original, roundTrip) {
		return errors.New("missing, null or empty optional field")
	}
	return nil
}

func identifier(s string) bool {
	return s != "" && strings.TrimSpace(s) == s && utf8.ValidString(s) && strings.IndexFunc(s, unicode.IsControl) < 0
}
func digest(s string) bool {
	return len(s) == 64 && lowerHex(s)
}
func lowerHex(s string) bool {
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
func (p Provider) valid() bool {
	return identifier(p.PluginID) && identifier(p.Component) && slices.Contains([]string{"project", "user", "installed", "embedded", "bundled"}, p.DiscoverySource)
}

var reviewerName = regexp.MustCompile("^[a-z][a-z0-9_-]*$")

func (r Reviewer) valid() bool {
	if !reviewerName.MatchString(r.ID) || !identifier(r.AdapterVersion) || !digest(r.ConfigSHA256) || !r.Owner.valid() || !r.Provider.valid() {
		return false
	}
	if r.ReviewerID != "" && !identifier(r.ReviewerID) || r.Model != "" && !identifier(r.Model) {
		return false
	}
	switch r.TrustKind {
	case "deterministic":
		return r.Model == ""
	case "external", "human":
		return true
	}
	return false
}

func (r Roster) validate() error {
	if r.TaskIDs == nil || len(r.Files) == 0 {
		return errors.New("empty roster")
	}
	for i, id := range r.TaskIDs {
		if !identifier(id) || i > 0 && r.TaskIDs[i-1] >= id {
			return errors.New("invalid or unordered task IDs")
		}
	}
	for i, f := range r.Files {
		p := f.Path
		if !identifier(p) || path.Clean(p) != p || !filepath.IsLocal(p) || strings.Contains(p, "\\") || p == "." || i > 0 && r.Files[i-1].Path >= p {
			return fmt.Errorf("invalid or unordered roster path at index %d", i)
		}
		if !slices.Contains([]string{"A", "M", "D", "C"}, f.Status) || f.Bytes < 0 || !digest(f.SHA256) {
			return fmt.Errorf("invalid roster file at index %d", i)
		}
	}
	return nil
}

func (q Request) validate() error {
	if q.Version != 1 || !identifier(q.ProjectID) || !digest(q.PolicySHA256) || !q.Reviewer.valid() {
		return errors.New("invalid version, project, policy or reviewer")
	}
	if err := q.Roster.validate(); err != nil {
		return err
	}
	if run := q.Run; run != nil {
		if q.Reviewer.Owner != q.Reviewer.Provider {
			return errors.New("workflow reviewer must use the selected gate owner")
		}
		if q.ReleaseID != "" || !identifier(run.RunID) || !identifier(run.From) || !identifier(run.To) ||
			run.BindingIndex < 0 || len(q.Roster.TaskIDs) != 1 || run.TaskID != q.Roster.TaskIDs[0] {
			return errors.New("invalid workflow scope")
		}
	} else if !identifier(q.ReleaseID) {
		return errors.New("missing release scope")
	}
	n := len(q.BaseRef)
	if n != 40 && n != 64 || len(q.HeadCommit) != n || !lowerHex(q.HeadCommit) || !lowerHex(q.BaseRef) {
		return errors.New("invalid commit pair")
	}
	// A release may review only declared HEAD files, without an interval.
	if q.HeadCommit == q.BaseRef && (q.Run != nil || slices.ContainsFunc(q.Roster.Files, func(f File) bool { return f.Status != "C" })) {
		return errors.New("invalid declared-file scope")
	}
	if !identifier(q.Root) || !filepath.IsAbs(q.Root) || filepath.Clean(q.Root) != q.Root {
		return errors.New("invalid absolute root")
	}
	if !utf8.ValidString(q.Guidance) || strings.TrimSpace(q.Guidance) == "" || !slices.Contains([]string{"all", "security", "performance", "maintainability"}, q.Focus) {
		return errors.New("invalid guidance or focus")
	}
	return nil
}

// Digest hashes compact V1 bytes in declaration order, omitting input_id.
// Producers must set focus (default "all") and sort the roster before hashing.
func (q Request) Digest() (string, error) {
	if err := q.validate(); err != nil {
		return "", err
	}
	q.InputID = ""
	raw, err := json.Marshal(q)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}
func (q Request) verified() error {
	expected, err := q.Digest()
	if err != nil {
		return err
	}
	if q.InputID != expected {
		return errors.New("request input_id mismatch")
	}
	return nil
}

// DecodeRequest refuses invalid scope and input identity before launch.
func DecodeRequest(raw []byte) (Request, error) {
	var q Request
	if err := decode(raw, &q); err != nil {
		return Request{}, err
	}
	if err := q.verified(); err != nil {
		return Request{}, err
	}
	return q, nil
}

func (r Response) matches(expected Reviewer) bool {
	if !identifier(r.ReviewerID) || r.TrustKind != expected.TrustKind ||
		expected.ReviewerID != "" && r.ReviewerID != expected.ReviewerID || expected.Model != "" && r.Model != expected.Model {
		return false
	}
	switch r.TrustKind {
	case "human":
		return r.ReviewerKind == "human" && r.Model == "" || r.ReviewerKind == "agent" && identifier(r.Model)
	case "deterministic":
		return r.ReviewerKind == "" && r.Model == ""
	case "external":
		return r.ReviewerKind == "" && identifier(r.Model)
	}
	return false
}

func (f Finding) valid(files []File) bool {
	if !slices.Contains([]string{"CRITICAL", "HIGH", "MEDIUM", "LOW", "INFO"}, f.Severity) || strings.TrimSpace(f.Message) == "" || f.Line < 0 {
		return false
	}
	if f.Category != "" && strings.TrimSpace(f.Category) == "" || f.Recommendation != "" && strings.TrimSpace(f.Recommendation) == "" {
		return false
	}
	_, ok := slices.BinarySearchFunc(files, f.File, func(file File, name string) int { return strings.Compare(file.Path, name) })
	return ok
}

// DecodeOutcome is shared by producers and consumers. Process failure takes
// precedence over stdout. No diagnostic includes untrusted output.
func DecodeOutcome(q Request, c Completion, raw []byte) Outcome {
	if c != Success {
		return Outcome{Reason: fmt.Sprintf("review did not complete (status %d)", c)}
	}
	if q.verified() != nil {
		return Outcome{Reason: "invalid request"}
	}
	var r Response
	if decode(raw, &r) != nil || r.Version != 1 || r.InputID != q.InputID || !r.matches(q.Reviewer) || strings.TrimSpace(r.Summary) == "" ||
		r.Findings == nil {
		return Outcome{Reason: "invalid reviewer response"}
	}
	for _, f := range r.Findings {
		if !f.valid(q.Roster.Files) {
			return Outcome{Reason: "invalid finding"}
		}
	}
	switch r.Disposition {
	case NoVerdict:
		if len(r.Findings) == 0 {
			return Outcome{Reason: "reviewer reported no verdict"}
		}
	case Rejected:
		return Outcome{Verdict: &r}
	case NeedsRevision:
		if len(r.Findings) > 0 {
			return Outcome{Verdict: &r}
		}
	case Approved:
		if r.TrustKind != "deterministic" {
			return Outcome{Verdict: &r}
		}
	case StructuralPassed:
		if r.TrustKind == "deterministic" {
			return Outcome{Verdict: &r}
		}
	}
	return Outcome{Reason: "invalid disposition"}
}
