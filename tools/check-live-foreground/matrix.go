package main

import (
	"encoding/json"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type resultRef struct {
	Repository string `json:"repository"`
	Ref        string `json:"ref"`
	Base       string `json:"base"`
	Head       string `json:"head"`
}

type foregroundRecord struct {
	Engine              string     `json:"engine"`
	WeftVersion         string     `json:"weft_version,omitempty"`
	EnginePath          *string    `json:"engine_path"`
	EngineVersion       *string    `json:"engine_version"`
	Model               *string    `json:"requested_model"`
	ModelSource         string     `json:"model_source"`
	Timeout             *string    `json:"execution_timeout"`
	Argv                []string   `json:"argv,omitempty"`
	ExitStatus          *int       `json:"exit_status"`
	Outcome             string     `json:"outcome,omitempty"`
	RunID               string     `json:"run_id,omitempty"`
	Result              *resultRef `json:"result_reference,omitempty"`
	Patch               string     `json:"patch,omitempty"`
	GitVerified         bool       `json:"git_verified"`
	NoPoolObserved      bool       `json:"no_pool_observed"`
	RuntimeStateWitness bool       `json:"runtime_state_witness"`
	Reason              string     `json:"reason,omitempty"`
}

type matrixRow struct {
	Engine     string `json:"engine"`
	Foreground string `json:"foreground"`
	Reason     string `json:"reason"`
	Evidence   string `json:"evidence"`
}

type evidenceMatrix struct {
	SchemaVersion int            `json:"schema_version"`
	Complete      bool           `json:"complete"`
	Rows          []matrixRow    `json:"rows"`
	HomeInvariant homeAssessment `json:"home_invariant"`
}

func buildMatrix(report preflightReport, records map[string]foregroundRecord, home homeAssessment) evidenceMatrix {
	matrix := evidenceMatrix{SchemaVersion: 2, Complete: home.Verdict == "PASS", HomeInvariant: home}
	for _, engine := range []string{"claude", "codex", "pi", "opencode"} {
		row := matrixRow{engine, "NOT VERIFIED", "missing_preflight", filepath.ToSlash(filepath.Join(engine, "foreground.json"))}
		prerequisite := slices.IndexFunc(report.Engines, func(e enginePreflight) bool { return e.Engine == engine })
		required := engine == "claude" || engine == "codex"
		if prerequisite != -1 {
			row = judgeCell(row, report.Engines[prerequisite], records[engine], required)
		}
		matrix.Complete = matrix.Complete && (!required || row.Foreground == "PASS")
		matrix.Rows = append(matrix.Rows, row)
	}
	return matrix
}

func judgeCell(row matrixRow, preflight enginePreflight, record foregroundRecord, required bool) matrixRow {
	row.Reason = preflight.blockedBy()
	if !required {
		row.Reason = "live_cell_out_of_scope"
		if preflight.Binary.Status == absent {
			row.Reason = "cli_absent"
		}
		return row
	}
	if row.Reason != "" {
		return row
	}
	row.Reason = "evidence_incomplete"
	if record.Reason != "" {
		row.Reason = record.Reason
	}
	if record.Engine != row.Engine || record.ExitStatus == nil {
		return row
	}
	if *record.ExitStatus != 0 || (record.Outcome != "" && record.Outcome != "completed") || record.Reason == "git_result_mismatch" {
		row.Foreground = "FAIL"
		return row
	}
	if record.Reason == "" && record.successEvidence(preflight) {
		row.Foreground, row.Reason = "PASS", "verified_result"
	}
	return row
}

func (r foregroundRecord) successEvidence(preflight enginePreflight) bool {
	return stampedVersion.MatchString(r.WeftVersion) && sameValue(r.EnginePath, preflight.Binary.Path) &&
		sameValue(r.EngineVersion, preflight.Version.Version) && sameValue(r.Model, preflight.Configuration.Model) &&
		sameValue(r.Timeout, preflight.Configuration.Timeout) && r.ModelSource == preflight.Configuration.ModelSource &&
		r.Outcome == "completed" && runIDPattern.MatchString(r.RunID) &&
		r.Result != nil && filepath.IsAbs(r.Result.Repository) && filepath.Base(r.Result.Repository) == ".git" &&
		strings.HasPrefix(r.Result.Ref, "refs/heads/") && commitPattern.MatchString(r.Result.Base) &&
		commitPattern.MatchString(r.Result.Head) && r.Result.Base != r.Result.Head &&
		len(r.Argv) > 0 && filepath.IsAbs(r.Argv[0]) &&
		slices.Equal(r.Argv[1:], liveArgs(r.Engine, *r.Model, filepath.Dir(r.Result.Repository))) &&
		r.Patch == "result.patch" && r.GitVerified && r.NoPoolObserved && r.RuntimeStateWitness
}

func sameValue(a, b *string) bool {
	return a != nil && b != nil && *a != "" && *a == *b
}

func (m evidenceMatrix) markdown() string {
	var out strings.Builder
	out.WriteString("| Engine | Foreground | Reason | Evidence |\n| --- | --- | --- | --- |\n")
	for _, row := range m.Rows {
		_, _ = fmt.Fprintf(&out, "| %s | %s | %s | [record](%s) |\n", row.Engine, row.Foreground, row.Reason, row.Evidence)
	}
	home := m.HomeInvariant
	_, _ = fmt.Fprintf(&out, "\n**Home invariant: %s** (%s)\n\n", home.Verdict, home.Reason)
	if home.Source == "recorded_observation" {
		_, _ = fmt.Fprintf(&out, "Source: recorded changed-path observation (no manifest): <code>%s</code>\n",
			html.EscapeString(strings.Join(strings.Fields(home.Observation), " ")))
	} else {
		out.WriteString("Source: before/after per-path manifests.\n")
	}
	for _, change := range home.Changes {
		_, _ = fmt.Fprintf(&out, "\n- <code>%s</code> (%s) — %s (%s)", html.EscapeString(change.Path), change.Change, change.Class, change.Reason)
	}
	if len(home.Changes) != 0 {
		out.WriteByte('\n')
	}
	return out.String()
}

func writeMatrix(dir string, matrix evidenceMatrix) error {
	if err := writeJSON(filepath.Join(dir, "matrix.json"), matrix); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "matrix.md"), []byte(matrix.markdown()), 0600) // #nosec G703 -- dir is the operator-named evidence directory of this local proof tool.
}

func rerenderMatrix(dir, observationPath string) error {
	var observation struct {
		Observation string           `json:"observation"`
		Changes     []observedChange `json:"changes"`
	}
	if err := readMatrixInput(observationPath, &observation); err != nil {
		return err
	}
	if observation.Changes == nil || strings.TrimSpace(observation.Observation) == "" {
		return fmt.Errorf("observation requires an observation string and a changes array")
	}
	changes := make(map[string]homeChange)
	for _, item := range observation.Changes {
		if (item.Path != "." && !filepath.IsLocal(item.Path)) || filepath.ToSlash(filepath.Clean(item.Path)) != item.Path {
			return fmt.Errorf("invalid observed path %q", item.Path)
		}
		if _, duplicate := changes[item.Path]; duplicate {
			return fmt.Errorf("duplicate observed path %q", item.Path)
		}
		switch item.Change {
		case "created", "modified", "deleted":
			changes[item.Path] = homeChange{observedChange: item}
		default:
			return fmt.Errorf("invalid change for observed path %q", item.Path)
		}
	}
	var report preflightReport
	if err := readMatrixInput(filepath.Join(dir, "preflight.json"), &report); err != nil {
		return err
	}
	records := make(map[string]foregroundRecord)
	for _, name := range []string{"claude", "codex", "pi", "opencode"} {
		var record foregroundRecord
		if err := readMatrixInput(filepath.Join(dir, name, "foreground.json"), &record); err != nil {
			return err
		}
		// Earlier runs wrote the home verdict into the execution reason.
		// The existing exit, result, patch and witness fields still decide execution.
		if record.Reason == "home_state_changed" || record.Reason == "home_state_unreadable" {
			record.Reason = ""
		}
		records[name] = record
	}
	return writeMatrix(dir, buildMatrix(report, records, classifyHome(changes, "recorded_observation", observation.Observation)))
}

func readMatrixInput(path string, value any) error {
	data, err := os.ReadFile(path) // #nosec G703 -- path is an operator-named evidence or observation file of this local proof tool.
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, value); err != nil {
		return fmt.Errorf("invalid JSON in %s", filepath.Base(path))
	}
	return nil
}
