package toolvocab

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
)

type Allowance struct {
	Provider Provider `json:"provider"`
	Key      string   `json:"key"`
	Reason   string   `json:"reason"`
}

var sharedUpdates = map[string][]string{
	"update": {"acceptance_criteria", "assigned_agent", "description", "estimated_hours", "name", "needs_design", "priority", "release_id", "status"},
	"batch":  {"needs_design", "status"},
}

var updateAllowances = map[string][]Allowance{
	"update": {
		{Hosted, "design_cleared_by", "hosted audited handoff takes the actor in update_fields; weft-local takes it at the top level"},
		{Hosted, "design_cleared_reason", "hosted audited handoff takes the reason in update_fields; weft-local takes it at the top level"},
		{Hosted, "due_date", "hosted stores an optional due date"},
		{Local, "wsjf_user_value", "weft-local owns WSJF scoring"},
		{Local, "wsjf_time_criticality", "weft-local owns WSJF scoring"},
		{Local, "wsjf_risk_reduction", "weft-local owns WSJF scoring"},
		{Local, "wsjf_job_size", "weft-local owns WSJF scoring"},
	},
	"batch": {
		{Local, "assigned_agent", "weft-local batch supports assignment"},
		{Local, "estimated_hours", "weft-local batch supports estimate edits"},
		{Local, "priority", "weft-local batch supports priority edits"},
		{Local, "release_id", "weft-local batch supports release moves"},
	},
}

// CheckUpdateFields checks a live provider's independently derived field set.
// Both providers can check against the contract without importing each other.
func CheckUpdateFields(provider Provider, fields map[string][]string) error {
	if provider != Local && provider != Hosted {
		return fmt.Errorf("unknown provider %q", provider)
	}
	var problems []error
	for _, action := range []string{"update", "batch"} {
		want := slices.Clone(sharedUpdates[action])
		for _, a := range updateAllowances[action] {
			if a.Provider == provider {
				want = append(want, a.Key)
			}
		}
		got := fields[action]
		for _, key := range want {
			if !slices.Contains(got, key) {
				problems = append(problems, fmt.Errorf("weft-local and hosted provider tasks.%s update_fields: %s missing %q", action, provider, key))
			}
		}
		for _, key := range got {
			if !slices.Contains(want, key) {
				problems = append(problems, fmt.Errorf("weft-local and hosted provider tasks.%s update_fields: %s unexpected %q", action, provider, key))
			}
		}
	}
	return errors.Join(problems...)
}

func CompareUpdateFields(local, hosted map[string][]string) error {
	return errors.Join(CheckUpdateFields(Local, local), CheckUpdateFields(Hosted, hosted))
}

var readAllowances = map[string][]Allowance{
	"record": {
		{Local, "locked_by", "weft-local exposes the local completion authority"},
		{Local, "wsjf", "weft-local exposes derived WSJF scoring"},
		{Local, "wsjf_user_value", "weft-local exposes WSJF scoring"},
		{Local, "wsjf_time_criticality", "weft-local exposes WSJF scoring"},
		{Local, "wsjf_risk_reduction", "weft-local exposes WSJF scoring"},
		{Local, "wsjf_job_size", "weft-local exposes WSJF scoring"},
		{Local, "wsjf_scored_at", "weft-local exposes the WSJF score timestamp"},
		{Local, "wsjf_scored_by", "weft-local exposes the WSJF score actor"},
		{Local, "wsjf_status", "weft-local describes score availability on list rows"},
		{Hosted, "actual_hours", "hosted effort reporting"},
		{Hosted, "completion_notes", "hosted completion detail"},
		{Hosted, "coordination_metadata", "hosted design projection"},
		{Hosted, "due_date", "hosted task scheduling"},
		{Hosted, "parent_task_id", "hosted subtask hierarchy"},
		{Hosted, "plan_file_path", "hosted plan reference"},
		{Hosted, "progress_log_count", "hosted progress summary"},
		{Hosted, "task_type", "hosted task classification"},
		{Local, "acceptance_criteria", "hosted omits unset acceptance criteria"},
		{Local, "assigned_agent", "hosted omits an unset assignee"},
		{Local, "description", "hosted omits an unset description"},
		{Local, "completed_at", "hosted omits an unset completion timestamp"},
		{Local, "epic_id", "hosted omits an unset epic link"},
		{Local, "estimated_hours", "hosted omits an unset effort estimate"},
		{Local, "journey_id", "hosted omits an unset journey link"},
		{Local, "project_id", "hosted omits an unset project link"},
		{Local, "release_id", "hosted omits an unset release link"},
	},
	"get envelope": {
		{Hosted, "action", "hosted wraps its task record in an operation envelope"},
		{Hosted, "success", "hosted wraps its task record in an operation envelope"},
		{Hosted, "task", "hosted nests its task record in the operation envelope"},
		{Hosted, "task_integrity", "hosted reports task filing integrity"},
	},
	"list envelope": {
		{Local, "applied_filters", "weft-local reports resolved workspace scope"},
		{Local, "isolated_count", "weft-local reports rows isolated by storage validation"},
		{Local, "isolated_tasks", "weft-local reports rows isolated by storage validation"},
		{Local, "recovery", "weft-local explains recovery for isolated rows"},
		{Local, "pattern_guidance", "weft-local reports contextual workflow guidance"},
		{Local, "items", "weft-local uses the standard paginated-items envelope"},
		{Hosted, "action", "hosted identifies the list action"},
		{Hosted, "count", "hosted exposes a top-level count"},
		{Hosted, "success", "hosted signals success in its operation envelope"},
		{Hosted, "task_integrity", "hosted reports task filing integrity"},
		{Hosted, "tasks", "hosted names its collection tasks"},
	},
	"list pagination": {
		{Local, "count", "weft-local uses count in the pagination envelope"},
		{Hosted, "returned", "hosted uses returned in the pagination envelope"},
	},
}

type TaskReads struct {
	Get  json.RawMessage `json:"get"`
	List json.RawMessage `json:"list"`
}

type ReadKeys struct {
	GetEnvelope  []string `json:"get_envelope"`
	GetRecord    []string `json:"get_record"`
	ListEnvelope []string `json:"list_envelope"`
	ListRecord   []string `json:"list_record"`
	Pagination   []string `json:"pagination"`
}

type observation struct {
	keys ReadKeys
	get  map[string]json.RawMessage
	row  map[string]json.RawMessage
}

// ObserveTaskReads inventories the real responses and verifies that the name
// and active claim can be read by the same consumer on both providers.
func ObserveTaskReads(provider Provider, calls TaskReads, taskID, taskName, claimant string) (ReadKeys, error) {
	o, err := observe(provider, calls, taskID)
	if err != nil {
		return ReadKeys{}, err
	}
	for _, record := range []map[string]json.RawMessage{o.get, o.row} {
		if stringField(record, "name") != taskName || taskName == "" || record["title"] != nil {
			return o.keys, fmt.Errorf("%s tasks get/list: expected canonical name %q, got %q", provider, taskName, stringField(record, "name"))
		}
		if stringField(record, "claimed_by") != claimant || claimant == "" || stringField(record, "claimed_at") == "" {
			return o.keys, fmt.Errorf("%s tasks get/list: active claim missing claimed_by or claimed_at", provider)
		}
	}
	return o.keys, nil
}

// CompareTaskReads compares both providers' serialized get and list records,
// pagination and envelopes. IDs may differ between the provider fixtures.
func CompareTaskReads(local, hosted ReadKeys) error {
	return errors.Join(
		compareReadKeys("get record", "record", local.GetRecord, hosted.GetRecord),
		compareReadKeys("list record", "record", local.ListRecord, hosted.ListRecord),
		compareReadKeys("get envelope", "get envelope", local.GetEnvelope, hosted.GetEnvelope),
		compareReadKeys("list envelope", "list envelope", local.ListEnvelope, hosted.ListEnvelope),
		compareReadKeys("list pagination", "list pagination", local.Pagination, hosted.Pagination),
	)
}

func compareReadKeys(surface, allowance string, local, hosted []string) error {
	var problems []error
	for _, side := range []struct {
		provider    Provider
		keys, other []string
	}{{Local, local, hosted}, {Hosted, hosted, local}} {
		for _, key := range side.keys {
			if slices.Contains(side.other, key) || slices.ContainsFunc(readAllowances[allowance], func(a Allowance) bool {
				return a.Provider == side.provider && a.Key == key
			}) {
				continue
			}
			problems = append(problems, fmt.Errorf("weft-local and hosted provider tasks %s: only %s has %q", surface, side.provider, key))
		}
	}
	return errors.Join(problems...)
}

func observe(provider Provider, calls TaskReads, taskID string) (observation, error) {
	var get, list, page map[string]json.RawMessage
	if err := json.Unmarshal(calls.Get, &get); err != nil {
		return observation{}, fmt.Errorf("%s tasks get: %w", provider, err)
	}
	if err := json.Unmarshal(calls.List, &list); err != nil {
		return observation{}, fmt.Errorf("%s tasks list: %w", provider, err)
	}
	if err := json.Unmarshal(list["pagination"], &page); err != nil {
		return observation{}, fmt.Errorf("%s tasks list pagination: %w", provider, err)
	}
	out := observation{get: get}
	listKey := "items"
	switch provider {
	case Hosted:
		listKey = "tasks"
		out.keys.GetEnvelope = slices.Sorted(maps.Keys(get))
		out.get = nil
		if err := json.Unmarshal(get["task"], &out.get); err != nil {
			return observation{}, fmt.Errorf("%s tasks get record: %w", provider, err)
		}
	case Local:
	default:
		return observation{}, fmt.Errorf("unknown provider %q", provider)
	}
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(list[listKey], &rows); err != nil {
		return observation{}, fmt.Errorf("%s tasks list rows: %w", provider, err)
	}
	for _, row := range rows {
		if stringField(row, "id") == taskID {
			out.row = row
			break
		}
	}
	if taskID == "" || stringField(out.get, "id") != taskID || out.row == nil {
		return observation{}, fmt.Errorf("%s: task %q missing from get or list", provider, taskID)
	}
	out.keys.GetRecord = slices.Sorted(maps.Keys(out.get))
	out.keys.ListEnvelope = slices.Sorted(maps.Keys(list))
	out.keys.ListRecord = slices.Sorted(maps.Keys(out.row))
	out.keys.Pagination = slices.Sorted(maps.Keys(page))
	return out, nil
}

func stringField(object map[string]json.RawMessage, name string) string {
	var value string
	_ = json.Unmarshal(object[name], &value)
	return value
}
