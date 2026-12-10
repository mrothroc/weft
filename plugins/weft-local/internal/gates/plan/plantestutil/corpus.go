// This file is a TEST helper but lives outside _test.go so a sibling
// plugin can share the schema struct via a small wrapper. It is only
// referenced from tests; production code must not depend on this package.
//
// If you change FixtureFile, mirror the change in any sibling plugin's
// plan-gate corpus helper so all repos deserialize fixtures identically.

package plantestutil

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"wefthq.dev/weft/plugins/weft-local/internal/gates/plan"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// FixtureRelease is the release metadata embedded in a fixture file. Only
// the fields that the deterministic plan gates actually read are included
// so the schema does not drift with unrelated release-model changes.
type FixtureRelease struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

// FixtureTask is a JSON-friendly mirror of PlanTask (and the cloud-side
// PlanTask) with snake_case keys so fixtures stay readable by humans.
// DependsOn carried inline rather than via a separate dep map keeps each
// fixture file self-contained.
type FixtureTask struct {
	*model.WSJFFactors
	ID                 string   `json:"id"`
	Title              string   `json:"title"`
	AcceptanceCriteria string   `json:"acceptance_criteria"`
	EstimatedHours     float64  `json:"estimated_hours"`
	DependsOn          []string `json:"depends_on"`
	Status             string   `json:"status"`
	Description        string   `json:"description"`
	Priority           string   `json:"priority"`
}

// FixtureFile is one corpus fixture: a release plan plus enough metadata
// to identify it in test output. Cross-repo equivalence asserts that BOTH
// plugins produce identical canonical findings for every fixture in this
// corpus.
type FixtureFile struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Release     FixtureRelease `json:"release"`
	Tasks       []FixtureTask  `json:"tasks"`
}

// CanonicalFinding is the cross-repo comparison surface. It strips fields
// (recommendation text, etc.) that are documentation rather than semantics
// and normalizes severity/category casing so trivial textual drift does
// not produce false positives. If a fix really IS semantic, the message
// changes too.
type CanonicalFinding struct {
	Severity string `json:"severity"`
	Category string `json:"category"`
	Message  string `json:"message"`
}

// GateResult is the per-fixture per-gate output the harness produces. Both
// repos serialize this same shape so a third tool (or a sibling test) can
// compare outputs byte-for-byte.
type GateResult struct {
	Fixture  string             `json:"fixture"`
	Gate     string             `json:"gate"`
	Findings []CanonicalFinding `json:"findings"`
}

// goldenFilename is the comparison-output file produced by tests; it is
// NOT a fixture itself and must be skipped during corpus loading.
const goldenFilename = "golden.json"

// LoadCorpus loads every *.json file in dir as a FixtureFile, sorted by
// name so iteration order is deterministic across runs and across repos.
// Returns the fixtures in lexical order; tests should iterate in this
// order to keep dump output diff-friendly. The shared golden file (see
// goldenFilename) is intentionally skipped — it is the comparison target,
// not an input fixture.
func LoadCorpus(dir string) ([]FixtureFile, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read corpus dir %s: %w", dir, err)
	}
	var paths []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		if entry.Name() == goldenFilename {
			continue
		}
		paths = append(paths, filepath.Join(dir, entry.Name()))
	}
	sort.Strings(paths)

	out := make([]FixtureFile, 0, len(paths))
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", p, err)
		}
		var fixture FixtureFile
		if err := json.Unmarshal(data, &fixture); err != nil {
			return nil, fmt.Errorf("parse %s: %w", p, err)
		}
		if fixture.Name == "" {
			return nil, fmt.Errorf("%s: fixture missing name", p)
		}
		out = append(out, fixture)
	}
	return out, nil
}

// ToPlanTasks converts a fixture's task list into the local PlanTask shape
// the gates consume. Inline DependsOn from the fixture wins; the dep map
// argument to BuildPlanInput is unused for corpus fixtures because the
// fixture file is the single source of truth.
func (f FixtureFile) ToPlanTasks() []plan.PlanTask {
	out := make([]plan.PlanTask, len(f.Tasks))
	for i, t := range f.Tasks {
		// Copy DependsOn so callers cannot mutate the fixture-loaded slice.
		var deps []string
		if len(t.DependsOn) > 0 {
			deps = append([]string(nil), t.DependsOn...)
		}
		out[i] = plan.PlanTask{
			ID:                 t.ID,
			Title:              t.Title,
			AcceptanceCriteria: t.AcceptanceCriteria,
			EstimatedHours:     t.EstimatedHours,
			WSJFFactors:        t.WSJFFactors,
			DependsOn:          deps,
			Status:             t.Status,
			Description:        t.Description,
			Priority:           t.Priority,
		}
	}
	return out
}

// CanonicalizeFindings extracts the comparison-surface fields and sorts
// the slice deterministically (severity, category, message). Both repos
// must call this with the same severity/category strings; we do not
// normalize case here because intentional case drift IS a divergence
// the corpus is supposed to catch.
func CanonicalizeFindings[F any](findings []F, project func(F) CanonicalFinding) []CanonicalFinding {
	out := make([]CanonicalFinding, len(findings))
	for i, f := range findings {
		out[i] = project(f)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Severity != out[j].Severity {
			return out[i].Severity < out[j].Severity
		}
		if out[i].Category != out[j].Category {
			return out[i].Category < out[j].Category
		}
		return out[i].Message < out[j].Message
	})
	return out
}
