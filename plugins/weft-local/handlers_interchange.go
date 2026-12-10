package weftlocal

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"wefthq.dev/weft/internal/storepaths"

	"wefthq.dev/weft/pkg/syncinterchange"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

const interchangeRecordLimit = 100000

type interchangeSourceSets map[syncinterchange.EntityType]map[string]struct{}

type exportInterchangeParams struct {
	Output string `json:"output"`
}

// cleanInterchangePath normalizes an operator-supplied interchange file path.
//
// Path-confinement triage (CL5 R4 item 11 — accepted as non-actionable):
// export/import are operator-driven local CLI operations: the operator already
// has the filesystem access of the process and legitimately writes/reads
// anywhere they can (e.g. ~/dump.json, /tmp/x.json, ./out.json), so the path
// is NOT confined to a sandbox directory — doing so would break valid usage.
// filepath.Clean collapses traversal sequences (".." , redundant separators)
// to a normalized form so the path that is opened is exactly what it resolves
// to, removing ambiguity. An empty path is rejected by the caller before this
// runs.
func cleanInterchangePath(path string) string {
	return filepath.Clean(path)
}

func (p *Plugin) registerInterchangeHandlers() {
	registerHandler(p, "export", "export", "interchange", p.handleExportInterchange)
	registerHandler(p, "import", "import", "interchange", p.handleImportInterchange)
}

// lockInterchangeFile coordinates file reads and publication in this plugin.
func (p *Plugin) lockInterchangeFile(ctx context.Context) (func(), error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case p.interchangeFiles <- struct{}{}:
	}
	release := func() { <-p.interchangeFiles }
	if err := ctx.Err(); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

func (p *Plugin) handleExportInterchange(ctx context.Context, req exportInterchangeParams) (HandlerResult, error) {
	release, err := p.lockInterchangeFile(ctx)
	if err != nil {
		return HandlerResult{}, err
	}
	defer release()
	outputPath := cleanInterchangePath(req.Output)
	checked, err := storepaths.RefuseProtectedDestination(outputPath, nil, nil)
	if err != nil {
		return HandlerResult{}, invalidParams("output destination refused: %v", err)
	}
	defer func() { _ = checked.Close() }()

	// Export EVERY project regardless of status. A portable "you own your
	// data" export must not silently drop archived/inactive projects (and
	// their releases/epics/tasks) — and since releases are exported with
	// IncludeArchived, an active-only project filter would also orphan any
	// release whose parent project is archived. Empty Status = all statuses.
	projects, err := p.services.entity.Projects.List(ctx, storage.ProjectFilter{
		Limit: interchangeRecordLimit + 1,
	})
	if err != nil {
		return HandlerResult{}, protocolizeError(err, "project")
	}
	// interchangeRecordLimit is a hard ceiling on a single export list. Surface a
	// clear error rather than silently truncating the interchange file if a
	// store ever exceeds it (paginated/streamed export is a later concern).
	if err := checkInterchangeLimit("projects", len(projects)); err != nil {
		return HandlerResult{}, err
	}

	env := syncinterchange.NewEnvelope()
	sets := newInterchangeSourceSets()
	for _, project := range projects {
		env.Projects = append(env.Projects, syncinterchange.Project{
			SourceID:    project.ID,
			Name:        project.Name,
			Description: project.Description,
			Status:      project.Status,
			Priority:    project.Priority,
			ProcessName: project.ProcessName,
		})
		sets.add(syncinterchange.EntityProject, project.ID)
	}

	releases, err := p.services.entity.Releases.List(ctx, storage.ReleaseFilter{
		IncludeArchived: true,
		Limit:           interchangeRecordLimit + 1,
	})
	if err != nil {
		return HandlerResult{}, protocolizeError(err, "release")
	}
	if err := checkInterchangeLimit("releases", len(releases)); err != nil {
		return HandlerResult{}, err
	}
	for _, release := range releases {
		if !sets.has(syncinterchange.EntityProject, release.ProjectID) {
			logSkippedInterchangeRecord("release", release.ID, "project not exported")
			continue
		}
		env.Releases = append(env.Releases, syncinterchange.Release{
			SourceID:        release.ID,
			ProjectSourceID: release.ProjectID,
			Name:            release.Name,
			Description:     release.Description,
			Status:          release.Status,
			Labels:          append([]string(nil), release.Labels...),
			ReviewedAt:      release.ReviewedAt,
			SourceSHA:       release.SourceSHA,
		})
		sets.add(syncinterchange.EntityRelease, release.ID)
	}

	epics, err := p.services.entity.Epics.List(ctx, storage.EpicFilter{Limit: interchangeRecordLimit + 1})
	if err != nil {
		return HandlerResult{}, protocolizeError(err, "epic")
	}
	if err := checkInterchangeLimit("epics", len(epics)); err != nil {
		return HandlerResult{}, err
	}
	for _, epic := range epics {
		if !sets.has(syncinterchange.EntityProject, epic.ProjectID) {
			logSkippedInterchangeRecord("epic", epic.ID, "project not exported")
			continue
		}
		env.Epics = append(env.Epics, syncinterchange.Epic{
			SourceID:           epic.ID,
			ProjectSourceID:    epic.ProjectID,
			Name:               epic.Name,
			Description:        epic.Description,
			Status:             epic.Status,
			Priority:           epic.Priority,
			DueDate:            epic.DueDate,
			AcceptanceCriteria: epic.AcceptanceCriteria,
		})
		sets.add(syncinterchange.EntityEpic, epic.ID)
	}

	journeys, err := p.services.entity.Journeys.List(ctx, storage.JourneyFilter{Limit: interchangeRecordLimit + 1})
	if err != nil {
		return HandlerResult{}, protocolizeError(err, "journey")
	}
	if err := checkInterchangeLimit("journeys", len(journeys)); err != nil {
		return HandlerResult{}, err
	}
	for _, journey := range journeys {
		if journey.EpicID != "" && !sets.has(syncinterchange.EntityEpic, journey.EpicID) {
			logSkippedInterchangeRecord("journey", journey.ID, "epic not exported")
			continue
		}
		env.Journeys = append(env.Journeys, syncinterchange.Journey{
			SourceID:     journey.ID,
			EpicSourceID: journey.EpicID,
			Name:         journey.Name,
			Description:  journey.Description,
			Status:       journey.Status,
			Priority:     journey.Priority,
			DueDate:      journey.DueDate,
		})
		sets.add(syncinterchange.EntityJourney, journey.ID)
	}

	tasks, err := p.services.entity.Tasks.List(ctx, storage.TaskFilter{Limit: interchangeRecordLimit + 1})
	if err != nil {
		return HandlerResult{}, protocolizeError(err, "task")
	}
	if err := checkInterchangeLimit("tasks", len(tasks)); err != nil {
		return HandlerResult{}, err
	}
	for _, task := range tasks {
		if !sets.has(syncinterchange.EntityProject, task.ProjectID) {
			logSkippedInterchangeRecord("task", task.ID, "project not exported")
			continue
		}
		if task.EpicID != "" && !sets.has(syncinterchange.EntityEpic, task.EpicID) {
			logSkippedInterchangeRecord("task", task.ID, "epic not exported")
			continue
		}
		if task.JourneyID != "" && !sets.has(syncinterchange.EntityJourney, task.JourneyID) {
			logSkippedInterchangeRecord("task", task.ID, "journey not exported")
			continue
		}
		if task.ReleaseID != "" && !sets.has(syncinterchange.EntityRelease, task.ReleaseID) {
			logSkippedInterchangeRecord("task", task.ID, "release not exported")
			continue
		}
		env.Tasks = append(env.Tasks, syncinterchange.Task{
			SourceID:           task.ID,
			ProjectSourceID:    task.ProjectID,
			EpicSourceID:       task.EpicID,
			JourneySourceID:    task.JourneyID,
			ReleaseSourceID:    task.ReleaseID,
			Title:              task.Title,
			Description:        task.Description,
			AcceptanceCriteria: task.AcceptanceCriteria,
			Status:             string(task.Status),
			Priority:           task.Priority,
			AssignedTo:         task.AssignedTo,
			EstimatedHours:     task.EstimatedHours,
			CompletedAt:        task.CompletedAt,
			TaskWSJF:           exportTaskWSJF(task.TaskWSJF),
		})
		sets.add(syncinterchange.EntityTask, task.ID)
	}

	designs, err := p.services.workflow.Designs.List(ctx, storage.DesignFilter{Limit: interchangeRecordLimit + 1})
	if err != nil {
		return HandlerResult{}, protocolizeError(err, "design")
	}
	if err := checkInterchangeLimit("designs", len(designs)); err != nil {
		return HandlerResult{}, err
	}
	for _, design := range designs {
		if !sets.has(syncinterchange.EntityTask, design.TaskID) {
			logSkippedInterchangeRecord("design", design.ID, "task not exported")
			continue
		}
		env.Designs = append(env.Designs, syncinterchange.Design{
			SourceID:     design.ID,
			TaskSourceID: design.TaskID,
			Content:      design.Content,
			Author:       design.Author,
			Status:       design.Status,
			ReviewedAt:   design.ReviewedAt,
		})
		sets.add(syncinterchange.EntityDesign, design.ID)
	}

	decisions, err := p.services.knowledge.Decisions.List(ctx, storage.DecisionFilter{Limit: interchangeRecordLimit + 1})
	if err != nil {
		return HandlerResult{}, protocolizeError(err, "decision")
	}
	if err := checkInterchangeLimit("decisions", len(decisions)); err != nil {
		return HandlerResult{}, err
	}
	for _, decision := range decisions {
		if !sets.has(syncinterchange.EntityProject, decision.ProjectID) {
			logSkippedInterchangeRecord("decision", decision.ID, "project not exported")
			continue
		}
		env.Decisions = append(env.Decisions, syncinterchange.Decision{
			SourceID:        decision.ID,
			ProjectSourceID: decision.ProjectID,
			Title:           decision.Title,
			Description:     decision.Description,
			DecisionType:    decision.DecisionType,
			Status:          decision.Status,
			SupersededBy:    decision.SupersededBy,
			Rationale:       decision.Rationale,
			Alternatives:    append([]string(nil), decision.Alternatives...),
			DecidedBy:       decision.DecidedBy,
			ImpactLevel:     decision.ImpactLevel,
			Confidence:      decision.Confidence,
		})
		sets.add(syncinterchange.EntityDecision, decision.ID)
	}

	workLogs, err := p.store.ListWorkLogs(ctx, storage.WorkLogFilter{Limit: interchangeRecordLimit + 1})
	if err != nil {
		return HandlerResult{}, protocolizeError(err, "work_log")
	}
	if err := checkInterchangeLimit("work_logs", len(workLogs)); err != nil {
		return HandlerResult{}, err
	}
	for _, workLog := range workLogs {
		if workLog.TaskID != "" && !sets.has(syncinterchange.EntityTask, workLog.TaskID) {
			logSkippedInterchangeRecord("work_log", workLog.ID, "task not exported")
			continue
		}
		env.WorkLogs = append(env.WorkLogs, syncinterchange.WorkLog{
			SourceID:     workLog.ID,
			TaskSourceID: workLog.TaskID,
			AgentName:    workLog.AgentName,
			EventType:    workLog.EventType,
			Summary:      workLog.Summary,
			CreatedAt:    workLog.CreatedAt,
		})
		sets.add(syncinterchange.EntityWorkLog, workLog.ID)
	}

	if p.escStore != nil {
		escalations, err := p.escStore.ListAllEscalationsLimited(ctx, interchangeRecordLimit+1)
		if err != nil {
			return HandlerResult{}, protocolizeError(err, "escalation")
		}
		if err := checkInterchangeLimit("escalations", len(escalations)); err != nil {
			return HandlerResult{}, err
		}
		for _, esc := range escalations {
			if !sets.has(syncinterchange.EntityTask, esc.TaskID) {
				logSkippedInterchangeRecord("escalation", esc.ID, "task not exported")
				continue
			}
			env.Escalations = append(env.Escalations, syncinterchange.Escalation{
				SourceID:       esc.ID,
				TaskSourceID:   esc.TaskID,
				Question:       esc.Question,
				Options:        append([]string(nil), esc.Options...),
				Metadata:       cloneStringMap(esc.Metadata),
				ResolvedAt:     esc.ResolvedAt,
				Answer:         esc.Answer,
				ResolvedBy:     esc.ResolvedBy,
				ExecutorName:   esc.ExecutorName,
				ContextSummary: esc.ContextSummary,
				WorktreePath:   esc.WorktreePath,
				CreatedAt:      esc.CreatedAt,
			})
			sets.add(syncinterchange.EntityEscalation, esc.ID)
		}
	}

	taskDeps, err := p.services.entity.TaskDeps.ListDependencies(ctx, storage.TaskDependencyFilter{})
	if err != nil {
		return HandlerResult{}, protocolizeError(err, "task_dependency")
	}
	for _, dep := range taskDeps {
		if !sets.has(syncinterchange.EntityTask, dep.TaskID) || !sets.has(syncinterchange.EntityTask, dep.DependsOnTaskID) {
			logSkippedInterchangeRecord("task_dependency", dep.ID, "task endpoint not exported")
			continue
		}
		env.TaskDependencies = append(env.TaskDependencies, syncinterchange.TaskDependency{
			SourceID:              dep.ID,
			TaskSourceID:          dep.TaskID,
			DependsOnTaskSourceID: dep.DependsOnTaskID,
		})
	}

	releaseDeps, err := p.services.entity.ReleaseDeps.ListDependencies(ctx, storage.ReleaseDependencyFilter{})
	if err != nil {
		return HandlerResult{}, protocolizeError(err, "release_dependency")
	}
	for _, dep := range releaseDeps {
		if !sets.has(syncinterchange.EntityRelease, dep.ReleaseID) || !sets.has(syncinterchange.EntityRelease, dep.DependsOnReleaseID) {
			logSkippedInterchangeRecord("release_dependency", dep.ID, "release endpoint not exported")
			continue
		}
		env.ReleaseDependencies = append(env.ReleaseDependencies, syncinterchange.ReleaseDependency{
			SourceID:                 dep.ID,
			ReleaseSourceID:          dep.ReleaseID,
			DependsOnReleaseSourceID: dep.DependsOnReleaseID,
		})
	}

	relationships, err := p.store.ListRelationships(ctx, storage.KnowledgeRelFilter{Limit: interchangeRecordLimit + 1})
	if err != nil {
		return HandlerResult{}, protocolizeError(err, "knowledge")
	}
	if err := checkInterchangeLimit("knowledge", len(relationships)); err != nil {
		return HandlerResult{}, err
	}
	for _, rel := range relationships {
		fromType, ok := portableEntityType(rel.SourceType)
		if !ok {
			logSkippedInterchangeRecord("knowledge", rel.ID, "source type not portable")
			continue
		}
		toType, ok := portableEntityType(rel.TargetType)
		if !ok {
			logSkippedInterchangeRecord("knowledge", rel.ID, "target type not portable")
			continue
		}
		if !sets.has(fromType, rel.SourceID) || !sets.has(toType, rel.TargetID) {
			logSkippedInterchangeRecord("knowledge", rel.ID, "endpoint not exported")
			continue
		}
		env.Knowledge = append(env.Knowledge, syncinterchange.KnowledgeRelationship{
			SourceID:     rel.ID,
			FromSourceID: rel.SourceID,
			FromType:     fromType,
			ToSourceID:   rel.TargetID,
			ToType:       toType,
			RelationType: rel.RelationType,
			Description:  rel.Description,
		})
		sets.add(syncinterchange.EntityKnowledge, rel.ID)
	}

	data, err := syncinterchange.Marshal(env)
	if err != nil {
		return HandlerResult{}, &ProtocolError{Code: "INTERNAL", Message: fmt.Sprintf("marshal interchange file: %v", err)}
	}
	flags := os.O_RDWR
	if checked.Fresh() {
		flags |= os.O_CREATE | os.O_EXCL
	}
	file, err := checked.Root.OpenFile(checked.Name, flags, 0644)
	if err != nil {
		return HandlerResult{}, invalidParams("open output file: %v", err)
	}
	if err = checked.VerifyFile(file); err == nil {
		err = file.Truncate(0)
	}
	if err == nil {
		_, err = file.Write(data)
	}
	err = errors.Join(err, file.Close())
	if err != nil {
		return HandlerResult{}, invalidParams("write output file: %v", err)
	}

	counts := interchangeCounts(env)
	return result(map[string]any{
		"exported": totalInterchangeCount(counts),
		"path":     outputPath,
		"counts":   counts,
	}), nil
}
func checkInterchangeLimit(entity string, count int) error {
	// Export list calls fetch interchangeRecordLimit+1 as a sentinel. Exactly
	// interchangeRecordLimit rows is valid; only a larger count proves overflow.
	if count <= interchangeRecordLimit {
		return nil
	}
	return &ProtocolError{
		Code:    "INTERNAL",
		Message: fmt.Sprintf("export exceeds the %d-%s limit; cannot write a complete interchange file", interchangeRecordLimit, entity),
	}
}

func newInterchangeSourceSets() interchangeSourceSets {
	return interchangeSourceSets{}
}

func (s interchangeSourceSets) add(entityType syncinterchange.EntityType, id string) {
	if id == "" {
		return
	}
	if s[entityType] == nil {
		s[entityType] = map[string]struct{}{}
	}
	s[entityType][id] = struct{}{}
}

func (s interchangeSourceSets) has(entityType syncinterchange.EntityType, id string) bool {
	if id == "" {
		return false
	}
	ids := s[entityType]
	if ids == nil {
		return false
	}
	_, ok := ids[id]
	return ok
}

func portableEntityType(raw string) (syncinterchange.EntityType, bool) {
	entityType := syncinterchange.EntityType(strings.TrimSpace(strings.ToLower(raw)))
	if !syncinterchange.ValidEntityType(entityType) {
		return "", false
	}
	return entityType, true
}

func logSkippedInterchangeRecord(entity, sourceID, reason string) {
	slog.Default().Warn("skipping interchange record", "entity", entity, "source_id", sourceID, "reason", reason)
}

func interchangeCounts(env syncinterchange.Envelope) map[string]int {
	return map[string]int{
		"projects":             len(env.Projects),
		"releases":             len(env.Releases),
		"epics":                len(env.Epics),
		"journeys":             len(env.Journeys),
		"tasks":                len(env.Tasks),
		"designs":              len(env.Designs),
		"decisions":            len(env.Decisions),
		"knowledge":            len(env.Knowledge),
		"work_logs":            len(env.WorkLogs),
		"escalations":          len(env.Escalations),
		"task_dependencies":    len(env.TaskDependencies),
		"release_dependencies": len(env.ReleaseDependencies),
	}
}

func totalInterchangeCount(counts map[string]int) int {
	total := 0
	for _, v := range counts {
		total += v
	}
	return total
}

func cloneStringMap(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

func exportTaskWSJF(score *model.TaskWSJF) *syncinterchange.TaskWSJF {
	if score == nil {
		return nil
	}
	return &syncinterchange.TaskWSJF{
		UserValue: score.UserValue, TimeCriticality: score.TimeCriticality,
		RiskReduction: score.RiskReduction, JobSize: score.JobSize,
		ScoredBy: score.ScoredBy, ScoredAt: score.ScoredAt,
	}
}
