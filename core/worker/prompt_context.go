package worker

import "encoding/json"

// PromptFields are the neutral, domain-agnostic prompt inputs the workflow
// runner needs from an opaque task spec: a human title, a description body,
// and a success block. Core never interprets WHERE these came from in
// the spec — a PromptContextExtractor knows the spec shape and pulls them out.
type PromptFields struct {
	Title       string
	Description string
	Acceptance  string
	// AcceptanceBlock is a domain-owned pre-rendered prompt block to splice verbatim.
	AcceptanceBlock string
}

// PromptContextExtractor abstracts the spec-shape knowledge the workflow
// runner used to hardcode. The runner holds an opaque task-spec JSON
// (lease.TaskSpec) and must (a) read neutral prompt fields from it to build a
// preamble and gate input, and (b) write an augmented description back into the
// spec in whatever shape the active provider uses. Both operations require
// knowing the spec's field layout, which is a DOMAIN concern: the active
// plugin uses flat task_* fields / nested task envelopes whose names are the
// plugin's own vocabulary. Routing those operations through this interface
// keeps core/worker free of provider-specific field-name sniffing.
//
// The host wires the active plugin's extractor (reached over the daemon stdio
// protocol — see internal/cli) via WorkflowRunner.SetPromptContextExtractor.
// When no provider is active the runner uses defaultPromptContextExtractor,
// which understands only the neutral nested "task" envelope and is the
// "core has no domain" baseline.
type PromptContextExtractor interface {
	// Extract pulls the neutral prompt fields from the opaque task spec. It
	// must never error: an unrecognised shape yields zero-valued fields.
	Extract(taskSpec []byte) PromptFields

	// Augment writes augmentedDescription (the preamble-prefixed body that the
	// runner built from neutral inputs) back into taskSpec, backfilling taskID
	// and title into the spec's identity fields when they are absent. It
	// returns the updated spec JSON. On any failure it must return the input
	// taskSpec unchanged so the runner degrades to the un-augmented spec rather
	// than corrupting the lease.
	Augment(taskSpec []byte, taskID, title, augmentedDescription string) []byte
}

// defaultPromptContextExtractor is the domain-neutral baseline. It understands
// ONLY the generic nested "task" envelope — a spec of the form
// {"task": {"id","title","description"}} — which is the
// neutral execution-context shape the core/executor quest contract marshals to.
// It performs no provider-specific flat-field (task_title/task_description/…)
// recognition; that lives in the active plugin's extractor. With no provider
// active this preserves correct behaviour for the neutral spec shape.
type defaultPromptContextExtractor struct{}

// DefaultPromptContextExtractor returns the neutral baseline extractor used
// when no plugin provider is wired.
func DefaultPromptContextExtractor() PromptContextExtractor {
	return defaultPromptContextExtractor{}
}

func (defaultPromptContextExtractor) Extract(taskSpec []byte) PromptFields {
	var spec map[string]any
	if err := json.Unmarshal(taskSpec, &spec); err != nil || spec == nil {
		return PromptFields{}
	}
	task, _ := spec["task"].(map[string]any)
	return PromptFields{
		Title:       neutralMapString(task, "title"),
		Description: neutralMapString(task, "description"),
	}
}

func (defaultPromptContextExtractor) Augment(taskSpec []byte, taskID, title, augmentedDescription string) []byte {
	var spec map[string]any
	if err := json.Unmarshal(taskSpec, &spec); err != nil {
		return taskSpec
	}
	if spec == nil {
		spec = make(map[string]any)
	}
	task, _ := spec["task"].(map[string]any)
	if task == nil {
		task = make(map[string]any)
		spec["task"] = task
	}
	if neutralMapString(task, "id") == "" {
		task["id"] = taskID
	}
	if title != "" && neutralMapString(task, "title") == "" {
		task["title"] = title
	}
	task["description"] = augmentedDescription
	updated, err := json.Marshal(spec)
	if err != nil {
		return taskSpec
	}
	return updated
}

// neutralMapString reads a string value from a generic JSON object, returning
// "" for a nil map, missing key, or non-string value.
func neutralMapString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	value, ok := m[key]
	if !ok {
		return ""
	}
	str, _ := value.(string)
	return str
}
