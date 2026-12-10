package syncinterchange

import (
	"errors"
	"fmt"
	"time"
)

// MintFunc returns the fresh target ID for a source record.
type MintFunc func(entityType EntityType, sourceID string) (string, error)

// SourceMaps contains source-to-target ID mappings generated during Remap.
//
// ByType is authoritative: it is keyed by entity type, so a source ID that
// collides across two different entity types (source IDs are opaque per-type
// strings) maps unambiguously. Flat is a convenience/reporting view (a single
// source ID -> target ID map); it is only unambiguous when source IDs are
// globally unique across entity types. Reference rewriting always resolves
// through ByType, never Flat.
type SourceMaps struct {
	Flat   SourceMap
	ByType map[EntityType]SourceMap
}

var (
	// ErrDuplicateSourceID marks a repeated SourceID within the same entity type.
	ErrDuplicateSourceID = errors.New("duplicate source id")
	// ErrDanglingRef marks a non-empty source reference with no remapped target.
	ErrDanglingRef = errors.New("dangling source reference")
	// ErrUnknownEntityType marks a polymorphic reference with an unsupported type.
	ErrUnknownEntityType = errors.New("unknown entity type")
)

// Remap mints fresh target IDs for every record and rewrites all source-ID
// references to those target IDs. The input envelope is not mutated.
func Remap(env Envelope, mint MintFunc) (Envelope, SourceMaps, error) {
	maps := SourceMaps{
		Flat:   SourceMap{},
		ByType: map[EntityType]SourceMap{},
	}
	if mint == nil {
		return Envelope{}, maps, errors.New("missing mint function")
	}

	out := Envelope{Version: env.Version}

	if err := remapProjects(env, &out, maps, mint); err != nil {
		return Envelope{}, maps, err
	}
	if err := remapReleases(env, &out, maps, mint); err != nil {
		return Envelope{}, maps, err
	}
	if err := remapEpics(env, &out, maps, mint); err != nil {
		return Envelope{}, maps, err
	}
	if err := remapJourneys(env, &out, maps, mint); err != nil {
		return Envelope{}, maps, err
	}
	if err := remapTasks(env, &out, maps, mint); err != nil {
		return Envelope{}, maps, err
	}
	if err := remapDesigns(env, &out, maps, mint); err != nil {
		return Envelope{}, maps, err
	}
	if err := remapDecisions(env, &out, maps, mint); err != nil {
		return Envelope{}, maps, err
	}
	if err := remapWorkLogs(env, &out, maps, mint); err != nil {
		return Envelope{}, maps, err
	}
	if err := remapEscalations(env, &out, maps, mint); err != nil {
		return Envelope{}, maps, err
	}
	if err := remapTaskDependencies(env, &out, maps, mint); err != nil {
		return Envelope{}, maps, err
	}
	if err := remapReleaseDependencies(env, &out, maps, mint); err != nil {
		return Envelope{}, maps, err
	}
	if err := remapKnowledge(env, &out, maps, mint); err != nil {
		return Envelope{}, maps, err
	}

	if err := rewriteRefs(&out, maps.ByType); err != nil {
		return Envelope{}, maps, err
	}

	return out, maps, nil
}

func remapProjects(env Envelope, out *Envelope, maps SourceMaps, mint MintFunc) error {
	out.Projects = make([]Project, len(env.Projects))
	for i, rec := range env.Projects {
		target, err := mintRecord(maps, mint, EntityProject, rec.SourceID)
		if err != nil {
			return err
		}
		rec.SourceID = target
		out.Projects[i] = rec
	}
	return nil
}

func remapReleases(env Envelope, out *Envelope, maps SourceMaps, mint MintFunc) error {
	out.Releases = make([]Release, len(env.Releases))
	for i, rec := range env.Releases {
		target, err := mintRecord(maps, mint, EntityRelease, rec.SourceID)
		if err != nil {
			return err
		}
		rec.SourceID = target
		rec.Labels = cloneStrings(rec.Labels)
		rec.ReviewedAt = cloneTime(rec.ReviewedAt)
		out.Releases[i] = rec
	}
	return nil
}

func remapEpics(env Envelope, out *Envelope, maps SourceMaps, mint MintFunc) error {
	out.Epics = make([]Epic, len(env.Epics))
	for i, rec := range env.Epics {
		target, err := mintRecord(maps, mint, EntityEpic, rec.SourceID)
		if err != nil {
			return err
		}
		rec.SourceID = target
		rec.DueDate = cloneTime(rec.DueDate)
		out.Epics[i] = rec
	}
	return nil
}

func remapJourneys(env Envelope, out *Envelope, maps SourceMaps, mint MintFunc) error {
	out.Journeys = make([]Journey, len(env.Journeys))
	for i, rec := range env.Journeys {
		target, err := mintRecord(maps, mint, EntityJourney, rec.SourceID)
		if err != nil {
			return err
		}
		rec.SourceID = target
		rec.DueDate = cloneTime(rec.DueDate)
		out.Journeys[i] = rec
	}
	return nil
}

func remapTasks(env Envelope, out *Envelope, maps SourceMaps, mint MintFunc) error {
	out.Tasks = make([]Task, len(env.Tasks))
	for i, rec := range env.Tasks {
		target, err := mintRecord(maps, mint, EntityTask, rec.SourceID)
		if err != nil {
			return err
		}
		rec.SourceID = target
		rec.CompletedAt = cloneTime(rec.CompletedAt)
		out.Tasks[i] = rec
	}
	return nil
}

func remapDesigns(env Envelope, out *Envelope, maps SourceMaps, mint MintFunc) error {
	out.Designs = make([]Design, len(env.Designs))
	for i, rec := range env.Designs {
		target, err := mintRecord(maps, mint, EntityDesign, rec.SourceID)
		if err != nil {
			return err
		}
		rec.SourceID = target
		rec.ReviewedAt = cloneTime(rec.ReviewedAt)
		out.Designs[i] = rec
	}
	return nil
}

func remapDecisions(env Envelope, out *Envelope, maps SourceMaps, mint MintFunc) error {
	out.Decisions = make([]Decision, len(env.Decisions))
	for i, rec := range env.Decisions {
		target, err := mintRecord(maps, mint, EntityDecision, rec.SourceID)
		if err != nil {
			return err
		}
		rec.SourceID = target
		rec.Alternatives = cloneStrings(rec.Alternatives)
		out.Decisions[i] = rec
	}
	return nil
}

func remapWorkLogs(env Envelope, out *Envelope, maps SourceMaps, mint MintFunc) error {
	out.WorkLogs = make([]WorkLog, len(env.WorkLogs))
	for i, rec := range env.WorkLogs {
		target, err := mintRecord(maps, mint, EntityWorkLog, rec.SourceID)
		if err != nil {
			return err
		}
		rec.SourceID = target
		out.WorkLogs[i] = rec
	}
	return nil
}

func remapEscalations(env Envelope, out *Envelope, maps SourceMaps, mint MintFunc) error {
	out.Escalations = make([]Escalation, len(env.Escalations))
	for i, rec := range env.Escalations {
		target, err := mintRecord(maps, mint, EntityEscalation, rec.SourceID)
		if err != nil {
			return err
		}
		rec.SourceID = target
		rec.Options = cloneStrings(rec.Options)
		rec.Metadata = cloneStringMap(rec.Metadata)
		rec.ResolvedAt = cloneTime(rec.ResolvedAt)
		out.Escalations[i] = rec
	}
	return nil
}

func remapTaskDependencies(env Envelope, out *Envelope, maps SourceMaps, mint MintFunc) error {
	out.TaskDependencies = make([]TaskDependency, len(env.TaskDependencies))
	for i, rec := range env.TaskDependencies {
		target, err := mintRecord(maps, mint, EntityTaskDependency, rec.SourceID)
		if err != nil {
			return err
		}
		rec.SourceID = target
		out.TaskDependencies[i] = rec
	}
	return nil
}

func remapReleaseDependencies(env Envelope, out *Envelope, maps SourceMaps, mint MintFunc) error {
	out.ReleaseDependencies = make([]ReleaseDependency, len(env.ReleaseDependencies))
	for i, rec := range env.ReleaseDependencies {
		target, err := mintRecord(maps, mint, EntityReleaseDependency, rec.SourceID)
		if err != nil {
			return err
		}
		rec.SourceID = target
		out.ReleaseDependencies[i] = rec
	}
	return nil
}

func remapKnowledge(env Envelope, out *Envelope, maps SourceMaps, mint MintFunc) error {
	out.Knowledge = make([]KnowledgeRelationship, len(env.Knowledge))
	for i, rec := range env.Knowledge {
		target, err := mintRecord(maps, mint, EntityKnowledge, rec.SourceID)
		if err != nil {
			return err
		}
		rec.SourceID = target
		out.Knowledge[i] = rec
	}
	return nil
}

func mintRecord(maps SourceMaps, mint MintFunc, entityType EntityType, sourceID string) (string, error) {
	if maps.ByType[entityType] == nil {
		maps.ByType[entityType] = SourceMap{}
	}
	if _, exists := maps.ByType[entityType][sourceID]; exists {
		return "", fmt.Errorf("%w: %s %q", ErrDuplicateSourceID, entityType, sourceID)
	}
	target, err := mint(entityType, sourceID)
	if err != nil {
		return "", fmt.Errorf("mint %s %q: %w", entityType, sourceID, err)
	}
	maps.ByType[entityType][sourceID] = target
	maps.Flat[sourceID] = target
	return target, nil
}

func rewriteRefs(out *Envelope, byType map[EntityType]SourceMap) error {
	for i := range out.Releases {
		ref, err := resolveField(byType, EntityProject, out.Releases[i].ProjectSourceID, EntityRelease, out.Releases[i].SourceID, "project_source_id")
		if err != nil {
			return err
		}
		out.Releases[i].ProjectSourceID = ref
	}
	for i := range out.Epics {
		ref, err := resolveField(byType, EntityProject, out.Epics[i].ProjectSourceID, EntityEpic, out.Epics[i].SourceID, "project_source_id")
		if err != nil {
			return err
		}
		out.Epics[i].ProjectSourceID = ref
	}
	for i := range out.Journeys {
		ref, err := resolveField(byType, EntityEpic, out.Journeys[i].EpicSourceID, EntityJourney, out.Journeys[i].SourceID, "epic_source_id")
		if err != nil {
			return err
		}
		out.Journeys[i].EpicSourceID = ref
	}
	for i := range out.Tasks {
		projectRef, err := resolveField(byType, EntityProject, out.Tasks[i].ProjectSourceID, EntityTask, out.Tasks[i].SourceID, "project_source_id")
		if err != nil {
			return err
		}
		epicRef, err := resolveField(byType, EntityEpic, out.Tasks[i].EpicSourceID, EntityTask, out.Tasks[i].SourceID, "epic_source_id")
		if err != nil {
			return err
		}
		journeyRef, err := resolveField(byType, EntityJourney, out.Tasks[i].JourneySourceID, EntityTask, out.Tasks[i].SourceID, "journey_source_id")
		if err != nil {
			return err
		}
		releaseRef, err := resolveField(byType, EntityRelease, out.Tasks[i].ReleaseSourceID, EntityTask, out.Tasks[i].SourceID, "release_source_id")
		if err != nil {
			return err
		}
		out.Tasks[i].ProjectSourceID = projectRef
		out.Tasks[i].EpicSourceID = epicRef
		out.Tasks[i].JourneySourceID = journeyRef
		out.Tasks[i].ReleaseSourceID = releaseRef
	}
	for i := range out.Designs {
		ref, err := resolveField(byType, EntityTask, out.Designs[i].TaskSourceID, EntityDesign, out.Designs[i].SourceID, "task_source_id")
		if err != nil {
			return err
		}
		out.Designs[i].TaskSourceID = ref
	}
	for i := range out.Decisions {
		projectRef, err := resolveField(byType, EntityProject, out.Decisions[i].ProjectSourceID, EntityDecision, out.Decisions[i].SourceID, "project_source_id")
		if err != nil {
			return err
		}
		replacementRef, err := resolveField(byType, EntityDecision, out.Decisions[i].SupersededBy, EntityDecision, out.Decisions[i].SourceID, "superseded_by")
		if err != nil {
			return err
		}
		out.Decisions[i].ProjectSourceID = projectRef
		out.Decisions[i].SupersededBy = replacementRef
	}
	for i := range out.WorkLogs {
		ref, err := resolveField(byType, EntityTask, out.WorkLogs[i].TaskSourceID, EntityWorkLog, out.WorkLogs[i].SourceID, "task_source_id")
		if err != nil {
			return err
		}
		out.WorkLogs[i].TaskSourceID = ref
	}
	for i := range out.Escalations {
		ref, err := resolveField(byType, EntityTask, out.Escalations[i].TaskSourceID, EntityEscalation, out.Escalations[i].SourceID, "task_source_id")
		if err != nil {
			return err
		}
		out.Escalations[i].TaskSourceID = ref
	}
	for i := range out.TaskDependencies {
		taskRef, err := resolveField(byType, EntityTask, out.TaskDependencies[i].TaskSourceID, EntityTaskDependency, out.TaskDependencies[i].SourceID, "task_source_id")
		if err != nil {
			return err
		}
		dependsOnRef, err := resolveField(byType, EntityTask, out.TaskDependencies[i].DependsOnTaskSourceID, EntityTaskDependency, out.TaskDependencies[i].SourceID, "depends_on_task_source_id")
		if err != nil {
			return err
		}
		out.TaskDependencies[i].TaskSourceID = taskRef
		out.TaskDependencies[i].DependsOnTaskSourceID = dependsOnRef
	}
	for i := range out.ReleaseDependencies {
		releaseRef, err := resolveField(byType, EntityRelease, out.ReleaseDependencies[i].ReleaseSourceID, EntityReleaseDependency, out.ReleaseDependencies[i].SourceID, "release_source_id")
		if err != nil {
			return err
		}
		dependsOnRef, err := resolveField(byType, EntityRelease, out.ReleaseDependencies[i].DependsOnReleaseSourceID, EntityReleaseDependency, out.ReleaseDependencies[i].SourceID, "depends_on_release_source_id")
		if err != nil {
			return err
		}
		out.ReleaseDependencies[i].ReleaseSourceID = releaseRef
		out.ReleaseDependencies[i].DependsOnReleaseSourceID = dependsOnRef
	}
	for i := range out.Knowledge {
		if !ValidEntityType(out.Knowledge[i].FromType) {
			return fmt.Errorf("%w: knowledge %q from_type %q", ErrUnknownEntityType, out.Knowledge[i].SourceID, out.Knowledge[i].FromType)
		}
		if !ValidEntityType(out.Knowledge[i].ToType) {
			return fmt.Errorf("%w: knowledge %q to_type %q", ErrUnknownEntityType, out.Knowledge[i].SourceID, out.Knowledge[i].ToType)
		}
		fromRef, err := resolveField(byType, out.Knowledge[i].FromType, out.Knowledge[i].FromSourceID, EntityKnowledge, out.Knowledge[i].SourceID, "from_source_id")
		if err != nil {
			return err
		}
		toRef, err := resolveField(byType, out.Knowledge[i].ToType, out.Knowledge[i].ToSourceID, EntityKnowledge, out.Knowledge[i].SourceID, "to_source_id")
		if err != nil {
			return err
		}
		out.Knowledge[i].FromSourceID = fromRef
		out.Knowledge[i].ToSourceID = toRef
	}
	return nil
}

func resolveField(byType map[EntityType]SourceMap, parentType EntityType, oldRef string, entityType EntityType, sourceID, field string) (string, error) {
	target, err := resolve(byType, parentType, oldRef)
	if err != nil {
		return "", fmt.Errorf("%w: %s %q field %s references %s %q", err, entityType, sourceID, field, parentType, oldRef)
	}
	return target, nil
}

func resolve(byType map[EntityType]SourceMap, entityType EntityType, oldRef string) (string, error) {
	if oldRef == "" {
		return "", nil
	}
	if target, ok := byType[entityType][oldRef]; ok {
		return target, nil
	}
	return "", fmt.Errorf("%w: %s %q", ErrDanglingRef, entityType, oldRef)
}

func cloneStrings(in []string) []string {
	if in == nil {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func cloneStringMap(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneTime(in *time.Time) *time.Time {
	if in == nil {
		return nil
	}
	out := *in
	return &out
}
