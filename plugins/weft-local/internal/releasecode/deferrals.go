package releasecode

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"wefthq.dev/weft/core/jsonstrict"
)

type Deferral struct {
	Finding   string `json:"finding"`
	TaskID    string `json:"task_id"`
	NamedTest string `json:"named_test"`
	Reason    string `json:"reason"`
}

type DeferralAuditDraft struct {
	Deferral
	ReleaseID       string
	ReviewResultID  string
	ReviewAttemptID string
	Operator        string
	DeployCommit    string
}

func DecodeDeferrals(raw json.RawMessage) ([]Deferral, error) {
	if raw == nil {
		return nil, nil
	}
	var deferrals []Deferral
	if err := jsonstrict.Decode(raw, &deferrals); err != nil {
		return nil, fmt.Errorf("invalid code_review_deferrals: %w", err)
	}
	if len(deferrals) == 0 {
		return nil, fmt.Errorf("code_review_deferrals must be a nonempty array")
	}
	seen := make(map[string]bool, len(deferrals))
	for i := range deferrals {
		d := &deferrals[i]
		d.Finding = strings.TrimSpace(d.Finding)
		d.TaskID = strings.TrimSpace(d.TaskID)
		d.NamedTest = strings.TrimSpace(d.NamedTest)
		d.Reason = strings.TrimSpace(d.Reason)
		if err := d.Validate(); err != nil {
			return nil, fmt.Errorf("code_review_deferrals item %d: %w", i+1, err)
		}
		if seen[d.Finding] {
			return nil, fmt.Errorf("duplicate deferral for finding %q; supply one disposition per finding", d.Finding)
		}
		seen[d.Finding] = true
	}
	return deferrals, nil
}

func (d Deferral) Validate() error {
	switch {
	case strings.TrimSpace(d.Finding) == "":
		return fmt.Errorf("copy the finding reference from the latest review refusal")
	case strings.TrimSpace(d.TaskID) == "":
		return fmt.Errorf("link an open backlog task with task_id")
	case strings.TrimSpace(d.NamedTest) == "" || strings.ContainsAny(d.NamedTest, "\r\n"):
		return fmt.Errorf("supply one nonblank named_test from the task's acceptance criteria")
	case strings.TrimSpace(d.Reason) == "":
		return fmt.Errorf("supply a reason for deferring the finding")
	}
	return nil
}

var testNameToken = regexp.MustCompile(`[\pL\pN_]+(?:[./:#-][\pL\pN_]+)*`)
var inlineTestName = regexp.MustCompile("`([^`\\r\\n]+)`")

func CriteriaNameTest(criteria, name string) (bool, error) {
	if !utf8.ValidString(criteria) {
		return false, fmt.Errorf("invalid UTF-8")
	}
	for _, line := range strings.Split(criteria, "\n") {
		if entry, ok := strings.CutPrefix(strings.TrimSpace(line), "Test:"); ok && strings.TrimSpace(entry) == name {
			return true, nil
		}
	}
	for _, span := range inlineTestName.FindAllStringSubmatch(criteria, -1) {
		if span[1] == name {
			return true, nil
		}
	}
	for _, token := range testNameToken.FindAllString(criteria, -1) {
		if token == name {
			return true, nil
		}
	}
	return false, nil
}
