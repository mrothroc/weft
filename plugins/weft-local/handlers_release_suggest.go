package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"wefthq.dev/weft/plugins/weft-local/internal/gates/plan"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type releaseSuggestParams struct {
	ProjectID string          `json:"project_id"`
	MaxTasks  json.RawMessage `json:"max_tasks"`
}

func (p *Plugin) registerReleaseSuggest() {
	registerHandler(p, "releases", "suggest", "project", func(ctx context.Context, req releaseSuggestParams) (HandlerResult, error) {
		limit := plan.ReleaseSizeAdvisoryThreshold - 1
		if len(req.MaxTasks) > 0 {
			var n int
			if err := json.Unmarshal(req.MaxTasks, &n); err != nil || n < 1 {
				return HandlerResult{}, invalidParams("max_tasks must be a positive integer")
			}
			limit = n
		}
		var graph *suggestionGraph
		err := storage.ReadTx(ctx, p.store, func(tx storage.Store) error {
			var err error
			graph, err = loadSuggestionGraph(ctx, tx, req.ProjectID)
			return err
		})
		if err != nil {
			return HandlerResult{}, err
		}
		proposal := graph.propose(limit)
		return result(proposal), ctx.Err()
	})
}

type suggestionTask struct {
	TaskID    string `json:"task_id"`
	Name      string `json:"name"`
	ReleaseID string `json:"release_id"`
}

type suggestedTask struct {
	suggestionTask
	WSJF        string `json:"wsjf"`
	PulledInFor string `json:"pulled_in_for,omitempty"`
}

type blockedSuggestion struct {
	suggestionTask
	Reason    string   `json:"reason"`
	BlockedBy []string `json:"blocked_by,omitempty"`
}

type releaseSuggestion struct {
	Suggested []suggestedTask     `json:"suggested"`
	Blocked   []blockedSuggestion `json:"blocked"`
	Unscored  []suggestionTask    `json:"unscored"`
	Cap       int                 `json:"cap"`
}

// Keep open noncandidates in the graph so a cycle can be distinguished
// from a simple edge to work already underway.
func loadSuggestionGraph(ctx context.Context, tx storage.Store, project string) (*suggestionGraph, error) {
	if _, err := tx.GetProject(ctx, project); err != nil {
		return nil, err
	}
	releases, err := tx.ListReleases(ctx, storage.ReleaseFilter{ProjectID: project, Status: string(model.ReleaseStatusPlanned)})
	if err != nil {
		return nil, err
	}
	planned := map[string]bool{"": true}
	for _, r := range releases {
		planned[r.ID] = true
	}
	tasks, err := tx.ListTasks(ctx, storage.TaskFilter{ProjectID: project, OrderBy: storage.TaskOrderWSJF})
	if err != nil {
		return nil, err
	}
	g := &suggestionGraph{}
	// A known nil endpoint means the prerequisite is already complete.
	index := make(map[string]*suggestionNode, len(tasks))
	var ids []string
	scores := releaseTaskScores(tasks)
	for i, t := range tasks {
		if t.Status == model.TaskStatusCompleted {
			index[t.ID] = nil
			continue
		}
		n := &suggestionNode{task: suggestionTask{t.ID, t.Title, t.ReleaseID}, rank: i, score: scores[i].WSJF}
		n.candidate = planned[t.ReleaseID] && (t.Status == model.TaskStatusTodo || t.Status == model.TaskStatusNeedsDesign)
		index[t.ID] = n
		ids = append(ids, t.ID)
		g.nodes = append(g.nodes, n)
	}
	// Each ID binds one SQLite variable. Never issue an unrestricted nil filter.
	for batch := range slices.Chunk(ids, 500) {
		edges, err := tx.ListTaskDependencies(ctx, storage.TaskDependencyFilter{TaskIDs: batch})
		if err != nil {
			return nil, err
		}
		for _, edge := range edges {
			id := edge.DependsOnTaskID
			dep, known := index[id]
			if !known {
				// Only completion matters for references outside this project.
				external, err := tx.GetTask(ctx, id)
				if err != nil && !errors.Is(err, model.ErrNotFound) {
					return nil, err
				}
				if err != nil || external == nil || external.Status != model.TaskStatusCompleted {
					dep = &suggestionNode{task: suggestionTask{TaskID: id}}
				}
				index[id] = dep
			}
			if dep != nil {
				n := index[edge.TaskID]
				n.deps = append(n.deps, dep)
				dep.users = append(dep.users, n)
			}
		}
	}
	return g, nil
}
