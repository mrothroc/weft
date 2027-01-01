package verification

import (
	"encoding/json"
	"fmt"
	"path"
	"strings"
	"time"
)

type consumerReport struct {
	Invocations []ReceiptInvocation `json:"invocations,omitempty"`
	Kind        string              `json:"kind"`
	Version     int                 `json:"version"`
	Packages    []string            `json:"packages"`
	Total       int                 `json:"total"`
	Rules       []*consumerRow      `json:"rules"`
	floors      time.Duration
	sequence    int
}

type consumerRow struct {
	Index    int             `json:"index"`
	Package  string          `json:"package"`
	Run      string          `json:"run,omitempty"`
	Basis    string          `json:"basis"`
	Selected bool            `json:"selected"`
	State    string          `json:"state"`
	Result   string          `json:"result"`
	Reason   string          `json:"reason,omitempty"`
	Events   []consumerEvent `json:"events"`
	rule     consumerRule
}

type consumerEvent struct {
	Sequence  int           `json:"sequence"`
	Phase     string        `json:"phase"`
	Result    string        `json:"result"`
	Exit      *int          `json:"exit,omitempty"`
	Passed    int           `json:"passed"`
	Elapsed   time.Duration `json:"elapsed_ns"`
	Remaining time.Duration `json:"remaining_ns"`
}

func newConsumerReport(spec *consumerPolicySpec) *consumerReport {
	r := &consumerReport{Kind: "binary_consumers", Version: 1, Packages: []string{}}
	for i, rule := range spec.Rules {
		r.Rules = append(r.Rules, &consumerRow{Index: i, rule: rule, Package: rule.Package, Run: rule.Run, Basis: "unknown", Events: []consumerEvent{}})
	}
	return r
}

// A nil inventory means Git could not prove which rules may be omitted.
func (r *consumerReport) selectPaths(paths []string) {
	for _, row := range r.Rules {
		if paths == nil {
			row.Basis = "paths_unknown"
		} else {
			row.Basis = "no_match"
		prefixes:
			for _, prefix := range row.rule.Paths {
				for _, name := range paths {
					if strings.HasPrefix(name, prefix) {
						row.Basis = prefix
						break prefixes
					}
				}
			}
		}
		if row.Basis == "no_match" {
			row.State, row.Result, row.Reason = "skipped", "not_run", "path_not_matched"
			continue
		}
		row.Selected = true
		r.floors += row.rule.Minimum
	}
}

func (r *consumerReport) finish(e *Evaluation) error {
	var summary strings.Builder
	for _, row := range r.Rules {
		if row.State == "" {
			if row.Selected {
				row.State, row.Result, row.Reason = "skipped", "not_run", "prior_failure"
			} else {
				row.State, row.Result, row.Reason = "failed", "failed", "prerequisite_failed"
			}
		}
		fmt.Fprintf(&summary, " [%d] %s selected=%t", row.Index, row.Package, row.Selected)
		for _, event := range row.Events {
			fmt.Fprintf(&summary, " %s=%s", event.Phase, event.Result)
		}
		fmt.Fprintf(&summary, " %s %s", row.State, row.Result)
		if row.Reason != "" {
			summary.WriteString(" " + row.Reason)
		}
	}
	e.ConsumerSummary = summary.String()
	if e.CheckSucceeded {
		data, err := json.Marshal(r)
		if err != nil {
			return err
		}
		if len(data) > maxReceiptBytes {
			return fmt.Errorf("binary consumer evidence exceeds %d bytes", maxReceiptBytes)
		}
		e.Evidence = data
	}
	return nil
}

func (r *consumerReport) sample(plan testPlan) {
	for _, entry := range plan {
		r.Total += len(entry.packages)
		for _, pkg := range entry.packages {
			if len(r.Packages) >= 32 {
				break
			}
			if entry.dir != "." {
				pkg = packageArg(path.Join(entry.dir, pkg))
			}
			r.Packages = append(r.Packages, pkg[:min(len(pkg), 256)])
		}
	}
}
