// Package workspacescope defines the plugin-owned workspace resolution contract.
// It consumes facts supplied by a provider; it performs no filesystem or storage I/O.
package workspacescope

import (
	"sort"
	"strings"
)

const (
	RequiredCode    = "WORKSPACE_SCOPE_REQUIRED"
	RequiredMessage = "No project scope resolved. Bind this checkout with 'weft workspace bind <workspace-name>' and assign a project, pass --project-id <project-id>, or explicitly pass --all-projects."
	InvalidCode     = "INVALID_SCOPE_ARGUMENTS"
	ContextCode     = "SCOPE_CONTEXT_UNAVAILABLE"
)

// Request distinguishes an omitted project from an explicitly empty project.
type Request struct {
	ProjectID   *string
	AllProjects bool
}

// Workspace contains the provider's resolved membership. An empty ID means no
// workspace resolved. Providers must report dangling membership as an error.
type Workspace struct {
	ID         string
	Name       string
	ProjectIDs []string
}

// Result is either an explicit selection or a refusal. An empty selection is
// never implicitly all projects; AllProjects is the sole unrestricted variant.
type Result struct {
	ProjectIDs    []string
	AllProjects   bool
	Source        string
	WorkspaceID   string
	WorkspaceName string
	Code          string
	Message       string
}

// Resolve evaluates explicit scope before consulting the workspace provider.
func Resolve(req Request, lookup func() (Workspace, error)) Result {
	if req.ProjectID != nil {
		if strings.TrimSpace(*req.ProjectID) == "" {
			return Result{Code: InvalidCode, Message: "--project-id must be non-empty."}
		}
		if req.AllProjects {
			return Result{Code: InvalidCode, Message: "Use either --project-id or --all-projects, not both."}
		}
		return Result{ProjectIDs: []string{*req.ProjectID}, Source: "explicit"}
	}
	if req.AllProjects {
		return Result{ProjectIDs: []string{}, AllProjects: true, Source: "all"}
	}
	if lookup == nil {
		return Result{Code: ContextCode, Message: "Workspace context is unavailable."}
	}
	ws, err := lookup()
	if err != nil {
		return Result{Code: ContextCode, Message: "Workspace context is unavailable: " + err.Error()}
	}
	if ws.ID == "" || len(ws.ProjectIDs) == 0 {
		return Result{Code: RequiredCode, Message: RequiredMessage}
	}
	ids := append([]string(nil), ws.ProjectIDs...)
	sort.Strings(ids)
	out := ids[:0]
	for _, id := range ids {
		if id == "" || strings.TrimSpace(id) != id {
			return Result{Code: ContextCode, Message: "Workspace contains an invalid project assignment."}
		}
		if len(out) == 0 || out[len(out)-1] != id {
			out = append(out, id)
		}
	}
	return Result{ProjectIDs: out, Source: "workspace", WorkspaceID: ws.ID, WorkspaceName: ws.Name}
}
