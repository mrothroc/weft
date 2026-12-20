// Package docregions keeps explicitly generated regions in Markdown files in
// sync with repository-declared generators.
package docregions

import (
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/gatecache"
)

const (
	ExitCurrent     = 0
	ExitPolicy      = 1
	ExitOperational = 2

	RegistryPath = ".weft/doc-generators.yaml"
	Limitation   = "Only declared regions are checked, and a green result proves equality with generator output—not that the generator reads the right source or that unmarked prose is current."
)

// Options controls repository discovery and verification depth.
type Options struct {
	PrepareCache     func() (gatecache.Paths, error)
	IncludeUntracked bool
	Paranoid         bool
	// BuildGoGenerators compiles simple local go run packages before any
	// generator runs. Each run has its full timeout and produces fresh output.
	BuildGoGenerators bool
}

// Finding is a stable, machine-readable policy or operational observation.
type Finding struct {
	Code           string `json:"code"`
	Severity       string `json:"severity"`
	File           string `json:"file,omitempty"`
	ID             string `json:"id,omitempty"`
	Description    string `json:"description"`
	Recommendation string `json:"recommendation,omitempty"`
	operational    bool
}

// RegionStatus is one generated region reported by List.
type RegionStatus struct {
	File            string `json:"file"`
	ID              string `json:"id"`
	RegistryPresent bool   `json:"registry_entry_present"`
	TargetMatch     bool   `json:"target_match"`
}

// DocumentStatus records coverage for every discovered Markdown document.
type DocumentStatus struct {
	File        string `json:"file"`
	RegionCount int    `json:"region_count"`
}

// Report is returned by list, verify, and sync.
type Report struct {
	Operation  string           `json:"operation"`
	ExitCode   int              `json:"exit_code"`
	Current    bool             `json:"current"`
	Findings   []Finding        `json:"findings"`
	Regions    []RegionStatus   `json:"regions,omitempty"`
	Documents  []DocumentStatus `json:"documents,omitempty"`
	Changed    []string         `json:"changed,omitempty"`
	Limitation string           `json:"limitation"`
}

type registry struct {
	Generators map[string]generator
}

type generator struct {
	ID          string
	Command     []string
	Description string
	Target      string
	Timeout     time.Duration
}

type region struct {
	ID        string
	File      string
	BodyStart int
	BodyEnd   int
}

type document struct {
	Path      string
	WritePath string
	Data      []byte
	Mode      uint32
	Hash      [32]byte
	Newline   string
	Regions   []region
}

func policyFinding(code, severity, file, id, description, recommendation string) Finding {
	return Finding{
		Code: code, Severity: severity, File: file, ID: id,
		Description: description, Recommendation: recommendation,
	}
}

func operationalFinding(code, file, id, description, recommendation string) Finding {
	f := policyFinding(code, "CRITICAL", file, id, description, recommendation)
	f.operational = true
	return f
}

func finishReport(operation string, findings []Finding) Report {
	if findings == nil {
		findings = []Finding{}
	}
	exitCode := ExitCurrent
	for _, finding := range findings {
		if finding.operational {
			exitCode = ExitOperational
			break
		}
		exitCode = ExitPolicy
	}
	return Report{
		Operation:  operation,
		ExitCode:   exitCode,
		Current:    exitCode == ExitCurrent,
		Findings:   findings,
		Limitation: Limitation,
	}
}
