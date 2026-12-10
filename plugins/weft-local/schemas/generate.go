package schemas

// Full definitions are generator inputs. Task update fields and lifecycle enums
// are refreshed first. genparams merges the OpenAPI decision fields and local
// recording overlay, then applies suppressions and derives runtime contracts.
//
//go:generate go run ../internal/tools/gentaskschema -out full/tasks.json
//
// Release creation can record an inactive historical release, as import does
// when restoring an archived row. The lifecycle permits archiving from planned,
// so archived alone carries no deployment evidence.
//
//go:generate go run ../internal/tools/gentaskschema -release -out full/releases.json

// The page-size contract of every action that weft-local routes through its
// single parsePagination helper (mcp.DefaultLimit / mcp.MaxLimit) is derived
// from those constants: the numbers are declared as JSON Schema keywords
// (default/minimum/maximum) instead of being hand-copied into the description,
// so the host can render them generically. That set is every parsePagination
// caller, including the search actions (decisions search, knowledge search) and
// knowledge history. Work logs retain their bare array. Deriving the limits
// before genparams makes them available to the advertised schema. Paths are
// relative to this package directory.
//go:generate go run ../internal/tools/genlistlimits -schema full/releases.json -actions list
//go:generate go run ../internal/tools/genlistlimits -schema full/tasks.json -actions list,list_status_history,list_gate_evaluations,list_queue,list_work_logs
//go:generate go run ../internal/tools/genlistlimits -schema full/epics.json -actions list
//go:generate go run ../internal/tools/genlistlimits -schema full/journeys.json -actions list
//go:generate go run ../internal/tools/genlistlimits -schema full/designs.json -actions list
//go:generate go run ../internal/tools/genlistlimits -schema full/projects.json -actions list
//go:generate go run ../internal/tools/genlistlimits -schema full/decisions.json -actions list,search
//go:generate go run ../internal/tools/genlistlimits -schema full/knowledge.json -actions search,history
//go:generate go run ../internal/tools/genparams
