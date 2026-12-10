// Package toolvocab checks the tool vocabulary shared by SDLC providers.
package toolvocab

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

type Provider string

const (
	Local  Provider = "weft-local"
	Hosted Provider = "hosted provider"

	ArgumentPaths = "x-weft-argument-paths"
)

var designSections = []string{
	"problem_analysis", "proposed_solution", "implementation_plan",
	"technical_decisions", "testing_strategy", "risk_assessment",
}

func DesignSections() []string { return slices.Clone(designSections) }

// Row specifies the paths on a tool action. A retired spelling is reserved
// throughout that tool's requests, including hidden argument paths.
type Row struct {
	Tool      string   `json:"tool"`
	Action    string   `json:"action"`
	Path      string   `json:"path"`
	Type      string   `json:"type"`
	Required  bool     `json:"required,omitempty"`
	LocalOnly string   `json:"local_only,omitempty"`
	Retired   []string `json:"retired,omitempty"`
}

var vocabulary = func() []Row {
	rows := []Row{
		{Tool: "releases", Action: "list", Path: "all_statuses", Type: "boolean", Retired: []string{"include_archived"}},
		{Tool: "tasks", Action: "create", Path: "name", Type: "string", Required: true, Retired: []string{"title"}},
		{Tool: "tasks", Action: "create", Path: "assigned_agent", Type: "string", Retired: []string{"assigned_to"}},
		{Tool: "tasks", Action: "update", Path: "update_fields.name", Type: "string"},
		{Tool: "tasks", Action: "update", Path: "update_fields.assigned_agent", Type: "string"},
		{Tool: "tasks", Action: "update", Path: "name", Type: "string", LocalOnly: "weft-local accepts flat edits and maps CLI flags into update_fields"},
		{Tool: "tasks", Action: "update", Path: "assigned_agent", Type: "string", LocalOnly: "weft-local accepts flat edits and maps CLI flags into update_fields"},
		{Tool: "tasks", Action: "list", Path: "assigned_agent", Type: "string", LocalOnly: "weft-local implements an assignee filter"},
		{Tool: "tasks", Action: "batch", Path: "update_fields.assigned_agent", Type: "string", LocalOnly: "weft-local supports batch assignment"},
		{Tool: "tasks", Action: "get", Path: "task_id"},
		{Tool: "designs", Action: "create", Retired: []string{"content"}},
	}
	for _, action := range []string{"create", "store", "update"} {
		for _, section := range designSections {
			row := Row{Tool: "designs", Action: action, Path: section, Type: "string"}
			if action == "update" {
				row.LocalOnly = "the hosted provider assigns status on update and writes sections through store/create"
			}
			rows = append(rows, row)
		}
	}
	return rows
}()

// Rows returns the shared input vocabulary and explicit provider allowances.
func Rows() []Row {
	rows := slices.Clone(vocabulary)
	for i := range rows {
		rows[i].Retired = slices.Clone(rows[i].Retired)
	}
	return rows
}

func ChecksArgumentPaths(tool string) bool {
	for _, row := range vocabulary {
		if row.Tool == tool {
			return true
		}
	}
	return false
}

func RetiredInput(tool, path string) bool {
	for _, row := range vocabulary {
		if row.Tool == tool {
			for _, segment := range strings.Split(path, ".") {
				if slices.Contains(row.Retired, segment) {
					return true
				}
			}
		}
	}
	return false
}

//go:embed vocabulary.json
var generatedVocabulary []byte

// CheckGeneratedVocabulary verifies the copy shipped with this package,
// including in a downstream vendor directory.
func CheckGeneratedVocabulary() error {
	want, err := VocabularyJSON()
	if err != nil {
		return err
	}
	if !bytes.Equal(generatedVocabulary, want) {
		return errors.New("generated vocabulary is stale")
	}
	return nil
}

// VocabularyJSON renders the contract table, including exact parity allowances.
func VocabularyJSON() ([]byte, error) {
	out, err := json.MarshalIndent(struct {
		Inputs             []Row                  `json:"inputs"`
		SharedUpdateFields map[string][]string    `json:"shared_update_fields"`
		UpdateFields       map[string][]Allowance `json:"update_fields_allowances"`
		TaskReadFields     []string               `json:"task_read_fields"`
		TaskReadAllowances map[string][]Allowance `json:"task_read_allowances"`
	}{vocabulary, sharedUpdates, updateAllowances, []string{"name", "assigned_agent"}, readAllowances}, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}
