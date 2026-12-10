package weftlocal

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/pkg/syncinterchange"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// interchangeInternalCode is the protocol error code mapError emits for
// unclassified errors. It is the plugin-wide literal "INTERNAL" (see mapError in
// plugin.go), kept as a named constant here so the import-failure decorator can
// detect and re-message that fall-through case without drifting from mapError.
const interchangeInternalCode = "INTERNAL"

// interchangeImportUnsupported reports interchange records the active weft-local
// store could not persist, so the CALLER sees they were not written rather than
// the import silently dropping them. This honors the documented interchange
// contract (docs/architecture/interchange-format.md, "Cross-store divergences":
// a store that cannot persist a record kind reports it in the import result's
// unsupported set rather than dropping it silently).
//
// Escalations are unsupported only when neither a project root nor an explicit
// store is configured. An absent daemon.db at a configured root is supported:
// the explicit import write may create it after envelope validation.
// The cloud twin's importUnsupported has no escalations field because the cloud
// store always has an escalation write surface; both sides converge on the same
// report-don't-drop-silently contract.
type interchangeImportUnsupported struct {
	Escalations int `json:"escalations"`
}

type importInterchangeParams struct {
	File string `json:"file"`
}

type interchangeImportMaps struct {
	flat   syncinterchange.SourceMap
	byType map[syncinterchange.EntityType]syncinterchange.SourceMap
}

// Interchange field preservation matrix:
//   - project: exact fields Name, Description, Status, Priority, ProcessName; ID is remapped.
//   - release: exact ProjectID remap, Name, Description, Status, Labels, ReviewedAt, SourceSHA; ID is remapped.
//   - epic: exact ProjectID remap, Name, Description, Status, Priority, DueDate, AcceptanceCriteria; ID is remapped.
//   - journey: exact optional EpicID remap, Name, Description, Status, Priority, DueDate; ID is remapped.
//   - task: exact parent remaps plus Title, Description, AcceptanceCriteria, Status, Priority, AssignedTo, EstimatedHours and the WSJF scorecard;
//     ID is remapped; CompletedAt is preserved from the wire when present, otherwise server-stamped when status enters completed; ClaimedBy/ClaimedAt/LockedBy are not in the wire format.
//   - design: exact TaskID remap, Content, Author, Status, ReviewedAt via create+update; ID is remapped.
//   - decision: exact ProjectID/SupersededBy remaps, Title, Description, DecisionType, Status, Rationale,
//     Alternatives, DecidedBy, ImpactLevel, Confidence; ID is remapped.
//   - knowledge: exact endpoint type/id remaps, RelationType, Description; ID is remapped.
//   - work_log: exact optional TaskID remap, AgentName, EventType, Summary, CreatedAt; ID is remapped.
//   - escalation: exact TaskID remap, ID, CreatedAt, ResolvedAt, Answer, ResolvedBy, Question, Options, Metadata,
//     ExecutorName, ContextSummary, WorktreePath via InsertEscalation when an escalation store is present.
//   - task_dependency/release_dependency: exact endpoint remaps; edge IDs are remapped.
func (p *Plugin) handleImportInterchange(ctx context.Context, req importInterchangeParams) (HandlerResult, error) {
	if req.File == "" {
		return HandlerResult{}, invalidParams("missing required field: file")
	}

	release, err := p.lockInterchangeFile(ctx)
	if err != nil {
		return HandlerResult{}, err
	}
	data, err := os.ReadFile(cleanInterchangePath(req.File))
	release()
	if err != nil {
		return HandlerResult{}, invalidParams("read interchange file: %v", err)
	}
	env, err := syncinterchange.Unmarshal(data)
	if err != nil {
		return HandlerResult{}, invalidParams("%v", err)
	}
	if err := env.Validate(); err != nil {
		return HandlerResult{}, invalidParams("%v", err)
	}

	digest, err := interchangeEnvelopeDigest(env)
	if err != nil {
		return HandlerResult{}, &ProtocolError{Code: interchangeInternalCode, Message: fmt.Sprintf("digest interchange envelope: %v", err)}
	}

	var noop bool
	var noopSourceMap syncinterchange.SourceMap
	var importedCount int
	var finalSourceMap syncinterchange.SourceMap
	var escTx *escalation.ImportTx
	var escTxCommitted bool

	if p.escStore != nil && !p.nativeDecisions && len(env.Escalations) > 0 {
		beginner, ok := p.escStore.(interface {
			BeginImportTx(context.Context) (*escalation.ImportTx, error)
		})
		if !ok {
			return HandlerResult{}, &ProtocolError{Code: interchangeInternalCode, Message: "active owner has no import transaction"}
		}
		escTx, err = beginner.BeginImportTx(ctx)
		if err != nil {
			return HandlerResult{}, &ProtocolError{Code: interchangeInternalCode, Message: fmt.Sprintf("begin escalation import transaction: %v", err)}
		}
		defer func() {
			if !escTxCommitted {
				_ = escTx.Rollback()
			}
		}()
	}

	txErr := p.store.WithTx(ctx, func(tx storage.Store) error {
		ledger, ok := tx.(storage.InterchangeImportStore)
		if !ok {
			return &ProtocolError{Code: interchangeInternalCode, Message: "active store does not support transactional import"}
		}

		existing, err := ledger.GetInterchangeImport(ctx, digest)
		if err != nil {
			return err
		}
		if existing != nil {
			noop = true
			if err := json.Unmarshal([]byte(existing.SourceMapJSON), &noopSourceMap); err != nil {
				return fmt.Errorf("decode stored import source map: %w", err)
			}
			if p.escStore != nil {
				var missing []string
				for _, esc := range env.Escalations {
					if noopSourceMap[esc.SourceID] == "" {
						missing = append(missing, esc.SourceID)
					}
				}
				if len(missing) > 0 {
					return &ProtocolError{Code: "FAILED_PRECONDITION", Message: "prior import omitted escalation records; reconcile the earlier import before retrying", Details: map[string]any{"missing_escalation_source_ids": missing, "manual_repair_required": true}}
				}
			}
			return nil
		}

		txServices := buildServices(tx, p.projectRoot, p.enforceClaimAuthorship)
		var escWriter escalationImporter
		if p.nativeDecisions {
			var ok bool
			escWriter, ok = tx.(escalationImporter)
			if !ok {
				return &ProtocolError{Code: interchangeInternalCode, Message: "active owner has no transactional decision writer"}
			}
		} else if escTx != nil {
			escWriter = escTx
		}
		sourceMap, imported, entity, err := p.importInterchangeEnvelope(ctx, tx, txServices, escWriter, env)
		if err != nil {
			return importEntityError{entity: entity, imported: imported, cause: err}
		}

		countsJSON, err := json.Marshal(interchangeCounts(env))
		if err != nil {
			return fmt.Errorf("marshal import counts: %w", err)
		}
		sourceMapJSON, err := json.Marshal(sourceMap)
		if err != nil {
			return fmt.Errorf("marshal import source map: %w", err)
		}
		if _, err := ledger.CreateInterchangeImport(ctx, model.CreateInterchangeImport{
			EnvelopeSHA256: digest,
			FormatVersion:  env.Version,
			ImportedCount:  imported,
			CountsJSON:     string(countsJSON),
			SourceMapJSON:  string(sourceMapJSON),
		}); err != nil {
			return err
		}

		importedCount = imported
		finalSourceMap = sourceMap
		return nil
	})
	if txErr != nil {
		rollbackFailed := false
		if escTx != nil {
			if err := escTx.Rollback(); err != nil {
				rollbackFailed = true
				slog.Default().Warn("failed to roll back imported escalations after main import rollback", "error", err)
			}
		}
		var importErr importEntityError
		if errors.As(txErr, &importErr) {
			err := importFailureError(importErr.imported, importErr.entity, importErr.cause)
			if rollbackFailed {
				err = addProtocolDetails(err, map[string]any{"escalation_rollback_failed": true})
			}
			return HandlerResult{}, err
		}
		var protocolErr *ProtocolError
		if errors.As(txErr, &protocolErr) {
			if rollbackFailed {
				return HandlerResult{}, addProtocolDetails(protocolErr, map[string]any{"escalation_rollback_failed": true})
			}
			return HandlerResult{}, protocolErr
		}
		err := protocolizeError(txErr, "interchange")
		if rollbackFailed {
			err = addProtocolDetails(err, map[string]any{"escalation_rollback_failed": true})
		}
		return HandlerResult{}, err
	}

	// Caller-visible report of records this host could not persist. escStore==nil
	// is the condition under which importInterchangeEnvelope drops escalations
	// (escWriter is nil exactly when escStore is nil OR the envelope has no
	// escalations — see the escTx gate above and the escWriter branch below), so
	// this predicate is the authoritative mirror of that drop site. When escStore
	// is present, escalations are imported and this stays zero.
	unsupported := interchangeImportUnsupported{}
	if p.escStore == nil {
		unsupported.Escalations = len(env.Escalations)
	}

	// source_to_target is the flat (type-agnostic) source-ID -> target-ID view,
	// matching the T1 result contract. Per pkg/syncinterchange's SourceMaps
	// documentation, the flat map is unambiguous only when source IDs are
	// globally unique across entity types. weft-local IDs are 16-character hex
	// encodings of 8 crypto/rand bytes (internal/model.GenerateID), so a
	// cross-type collision is improbable. They carry no time component and are
	// neither monotonic nor usable as a chronological sort key. Internal
	// reference resolution during import always goes through the per-type maps
	// (interchangeImportMaps.byType), never this flat view, so a theoretical
	// cross-type source-ID collision cannot corrupt the imported graph — it
	// would only collapse two entries in this reporting map.
	if noop {
		return result(map[string]any{
			"imported":         0,
			"already_imported": true,
			"source_to_target": noopSourceMap,
			"unsupported":      unsupported,
		}), nil
	}
	if escTx != nil {
		if err := escTx.Commit(); err != nil {
			return HandlerResult{}, &ProtocolError{
				Code:    interchangeInternalCode,
				Message: fmt.Sprintf("interchange import committed main store rows but failed to commit escalation rows; manual repair required: %v", err),
				Details: map[string]any{
					"main_committed":             true,
					"escalation_commit_failed":   true,
					"manual_repair_required":     true,
					"imported":                   importedCount,
					"escalation_records_pending": len(env.Escalations),
				},
			}
		}
		escTxCommitted = true
	}
	return result(map[string]any{
		"imported":         importedCount,
		"already_imported": false,
		"source_to_target": finalSourceMap,
		"unsupported":      unsupported,
	}), nil
}

// interchangeEnvelopeDigest computes the idempotency key for an import: the
// SHA-256 of the envelope's CANONICAL marshaled form, not of the raw bytes read
// from the file. This is deliberate and load-bearing — do NOT "optimize" it to
// hash the raw file bytes. syncinterchange.Marshal emits a deterministic,
// field-ordered representation, so two interchange files that decode to the same
// envelope (differing only in whitespace, key order, or omitempty formatting)
// produce the SAME digest and therefore the SAME no-op-on-re-run behavior.
// Hashing the raw bytes would make idempotency brittle to cosmetic file
// differences. The extra Marshal is negligible next to the per-entity store
// writes the import then performs.
func interchangeEnvelopeDigest(env syncinterchange.Envelope) (string, error) {
	data, err := syncinterchange.Marshal(env)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

type importEntityError struct {
	entity   string
	imported int
	cause    error
}

func (e importEntityError) Error() string {
	return fmt.Sprintf("import %s after %d records: %v", e.entity, e.imported, e.cause)
}

func (e importEntityError) Unwrap() error {
	return e.cause
}

func addProtocolDetails(err error, details map[string]any) error {
	var pe *ProtocolError
	if !errors.As(err, &pe) {
		return err
	}
	merged := make(map[string]any, len(pe.Details)+len(details))
	for k, v := range pe.Details {
		merged[k] = v
	}
	for k, v := range details {
		merged[k] = v
	}
	return &ProtocolError{
		Code:    pe.Code,
		Message: pe.Message,
		Details: merged,
	}
}

// importFailureError surfaces a mid-import failure with the processed record
// count AND the underlying cause, instead of collapsing to a generic
// "internal error" that hides where the import failed.
//
// Import is transactional for storage.Store-backed entities: records created
// before the failing record have been rolled back. We route the cause through
// mapError to keep the typed
// classification (NOT_FOUND / CONFLICT / INVALID_PARAMS / FORBIDDEN), then
// decorate the resulting ProtocolError with the processed count — in both the
// human-readable Message and machine-readable Details. For the INTERNAL
// fall-through (where mapError would otherwise drop the message), the
// underlying error text is restored. Import causes are the plugin's own neutral
// errors (invalidInterchange) and service-layer errors, never raw SQLite column
// errors, so surfacing the message here does not leak storage internals.
func importFailureError(imported int, entity string, cause error) error {
	mapped := mapError(cause, entity)
	var pe *ProtocolError
	if !errors.As(mapped, &pe) {
		// mapError always returns a *ProtocolError for a non-nil error; this is
		// a defensive fallback that still preserves the count and cause.
		return &ProtocolError{
			Code:    interchangeInternalCode,
			Message: fmt.Sprintf("processed %d records before failure (rolled back): %v", imported, cause),
			Details: map[string]any{"imported": imported, "rolled_back": true},
		}
	}

	message := pe.Message
	if pe.Code == interchangeInternalCode {
		// mapError discards the cause for the INTERNAL fall-through; restore it
		// so the operator sees the real reason, not "internal error".
		message = fmt.Sprintf("processing %s: %v", entity, cause)
	}

	details := make(map[string]any, len(pe.Details)+1)
	for k, v := range pe.Details {
		details[k] = v
	}
	details["imported"] = imported
	details["rolled_back"] = true

	return &ProtocolError{
		Code:    pe.Code,
		Message: fmt.Sprintf("processed %d records before failure (rolled back): %s", imported, message),
		Details: details,
	}
}

type escalationImporter interface {
	InsertEscalation(ctx context.Context, esc *escalation.Escalation) (*escalation.Escalation, error)
}

func (p *Plugin) importInterchangeEnvelope(
	ctx context.Context,
	st storage.Store,
	svcs *services,
	escWriter escalationImporter,
	env syncinterchange.Envelope,
) (syncinterchange.SourceMap, int, string, error) {
	maps := newInterchangeImportMaps()
	imported := 0

	for _, project := range env.Projects {
		if err := maps.check(syncinterchange.EntityProject, project.SourceID); err != nil {
			return maps.flat, imported, "project", err
		}
		created, err := svcs.entity.Projects.Create(ctx, model.CreateProject{
			Name:        project.Name,
			Description: project.Description,
			Status:      project.Status,
			Priority:    project.Priority,
			ProcessName: project.ProcessName,
		})
		if err != nil {
			return maps.flat, imported, "project", err
		}
		maps.add(syncinterchange.EntityProject, project.SourceID, created.ID)
		imported++
	}

	for _, release := range env.Releases {
		if err := maps.check(syncinterchange.EntityRelease, release.SourceID); err != nil {
			return maps.flat, imported, "release", err
		}
		projectID, err := maps.resolveRequired(syncinterchange.EntityProject, release.ProjectSourceID, "release", "project_source_id")
		if err != nil {
			return maps.flat, imported, "release", err
		}
		created, err := svcs.entity.Releases.Create(ctx, model.CreateRelease{
			ProjectID:   projectID,
			Name:        release.Name,
			Description: release.Description,
			Status:      release.Status,
			Labels:      append([]string(nil), release.Labels...),
			ReviewedAt:  release.ReviewedAt,
			SourceSHA:   release.SourceSHA,
		})
		if err != nil {
			return maps.flat, imported, "release", err
		}
		maps.add(syncinterchange.EntityRelease, release.SourceID, created.ID)
		imported++
	}

	for _, epic := range env.Epics {
		if err := maps.check(syncinterchange.EntityEpic, epic.SourceID); err != nil {
			return maps.flat, imported, "epic", err
		}
		projectID, err := maps.resolveRequired(syncinterchange.EntityProject, epic.ProjectSourceID, "epic", "project_source_id")
		if err != nil {
			return maps.flat, imported, "epic", err
		}
		created, err := svcs.entity.Epics.Create(ctx, model.CreateEpic{
			ProjectID:          projectID,
			Name:               epic.Name,
			Description:        epic.Description,
			Status:             epic.Status,
			Priority:           epic.Priority,
			DueDate:            epic.DueDate,
			AcceptanceCriteria: epic.AcceptanceCriteria,
		})
		if err != nil {
			return maps.flat, imported, "epic", err
		}
		maps.add(syncinterchange.EntityEpic, epic.SourceID, created.ID)
		imported++
	}

	for _, journey := range env.Journeys {
		if err := maps.check(syncinterchange.EntityJourney, journey.SourceID); err != nil {
			return maps.flat, imported, "journey", err
		}
		epicID, err := maps.resolveOptional(syncinterchange.EntityEpic, journey.EpicSourceID, "journey", "epic_source_id")
		if err != nil {
			return maps.flat, imported, "journey", err
		}
		created, err := svcs.entity.Journeys.Create(ctx, model.CreateJourney{
			EpicID:      epicID,
			Name:        journey.Name,
			Description: journey.Description,
			Status:      journey.Status,
			Priority:    journey.Priority,
			DueDate:     journey.DueDate,
		})
		if err != nil {
			return maps.flat, imported, "journey", err
		}
		maps.add(syncinterchange.EntityJourney, journey.SourceID, created.ID)
		imported++
	}

	for _, task := range env.Tasks {
		if err := maps.check(syncinterchange.EntityTask, task.SourceID); err != nil {
			return maps.flat, imported, "task", err
		}
		projectID, err := maps.resolveRequired(syncinterchange.EntityProject, task.ProjectSourceID, "task", "project_source_id")
		if err != nil {
			return maps.flat, imported, "task", err
		}
		epicID, err := maps.resolveOptional(syncinterchange.EntityEpic, task.EpicSourceID, "task", "epic_source_id")
		if err != nil {
			return maps.flat, imported, "task", err
		}
		journeyID, err := maps.resolveOptional(syncinterchange.EntityJourney, task.JourneySourceID, "task", "journey_source_id")
		if err != nil {
			return maps.flat, imported, "task", err
		}
		releaseID, err := maps.resolveOptional(syncinterchange.EntityRelease, task.ReleaseSourceID, "task", "release_source_id")
		if err != nil {
			return maps.flat, imported, "task", err
		}
		// Import reproduces the source graph faithfully: a journey-less task in the
		// envelope stays journey-less. WithoutDefaultBacklogResolution suppresses
		// the interactive-create default-Backlog attachment so import does not
		// synthesize a journey/epic that has no counterpart in the source (which
		// would break round-trip fidelity and re-import idempotency).
		created, err := svcs.entity.Tasks.Create(ctx, model.CreateTask{
			ProjectID:          projectID,
			EpicID:             epicID,
			JourneyID:          journeyID,
			ReleaseID:          releaseID,
			Title:              task.Title,
			Description:        task.Description,
			AcceptanceCriteria: task.AcceptanceCriteria,
			Priority:           task.Priority,
			Status:             task.Status,
			AssignedTo:         task.AssignedTo,
			EstimatedHours:     task.EstimatedHours,
		}, service.WithoutDefaultBacklogResolution(), service.WithImportedTaskWSJF(importTaskWSJF(task.TaskWSJF)),
			service.WithImportedTaskRecord(task.CompletedAt))
		if err != nil {
			return maps.flat, imported, "task", err
		}
		maps.add(syncinterchange.EntityTask, task.SourceID, created.ID)
		imported++
	}

	for _, design := range env.Designs {
		if err := maps.check(syncinterchange.EntityDesign, design.SourceID); err != nil {
			return maps.flat, imported, "design", err
		}
		taskID, err := maps.resolveRequired(syncinterchange.EntityTask, design.TaskSourceID, "design", "task_source_id")
		if err != nil {
			return maps.flat, imported, "design", err
		}
		created, err := svcs.workflow.Designs.Create(ctx, model.CreateDesign{
			TaskID:  taskID,
			Content: design.Content,
			// Preserve the envelope exactly. An empty author is legitimate for
			// pre-v43 history and must not be replaced with importer identity.
			Author: design.Author,
		})
		if err != nil {
			return maps.flat, imported, "design", err
		}
		maps.add(syncinterchange.EntityDesign, design.SourceID, created.ID)
		imported++
		if design.Status != "" || design.ReviewedAt != nil {
			update := model.UpdateDesign{ReviewedAt: design.ReviewedAt}
			if design.Status != "" {
				update.Status = &design.Status
			}
			if design.Status == string(model.DesignStatusApproved) {
				historical, ok := st.(storage.HistoricalDesignWriter)
				if !ok {
					return maps.flat, imported, "design", model.ErrServiceUnavailable
				}
				if _, err := historical.RestoreHistoricalDesign(ctx, created.ID, update); err != nil {
					return maps.flat, imported, "design", err
				}
			} else if _, err := svcs.workflow.Designs.Update(ctx, created.ID, update); err != nil {
				return maps.flat, imported, "design", err
			}
		}
	}

	for _, decision := range env.Decisions {
		if err := maps.check(syncinterchange.EntityDecision, decision.SourceID); err != nil {
			return maps.flat, imported, "decision", err
		}
		projectID, err := maps.resolveRequired(syncinterchange.EntityProject, decision.ProjectSourceID, "decision", "project_source_id")
		if err != nil {
			return maps.flat, imported, "decision", err
		}
		created, err := svcs.knowledge.Decisions.RestoreFromInterchange(ctx, model.CreateDecision{
			ProjectID:    projectID,
			Title:        decision.Title,
			Description:  decision.Description,
			DecisionType: decision.DecisionType,
			Status:       decision.Status,
			Rationale:    decision.Rationale,
			Alternatives: append([]string(nil), decision.Alternatives...),
			DecidedBy:    decision.DecidedBy,
			ImpactLevel:  decision.ImpactLevel,
			Confidence:   decision.Confidence,
		})
		if err != nil {
			return maps.flat, imported, "decision", err
		}
		maps.add(syncinterchange.EntityDecision, decision.SourceID, created.ID)
		imported++
	}

	// All decision IDs are now known, so forward pointers can be restored
	// independently of decision order in the envelope. This is a reproduction
	// path: it does not create history or run supersession authoring rules.
	for _, decision := range env.Decisions {
		if decision.SupersededBy == "" {
			continue
		}
		restorer, ok := st.(storage.InterchangeRestoreStore)
		if !ok {
			return maps.flat, imported, "decision", fmt.Errorf("active store does not support decision interchange restore: %w", model.ErrServiceUnavailable)
		}
		decisionID, err := maps.resolveRequired(syncinterchange.EntityDecision, decision.SourceID, "decision", "source_id")
		if err != nil {
			return maps.flat, imported, "decision", err
		}
		replacementID, err := maps.resolveRequired(syncinterchange.EntityDecision, decision.SupersededBy, "decision", "superseded_by")
		if err != nil {
			return maps.flat, imported, "decision", err
		}
		if err := restorer.RestoreDecisionSupersededBy(ctx, decisionID, replacementID); err != nil {
			return maps.flat, imported, "decision", err
		}
	}

	for _, workLog := range env.WorkLogs {
		if err := maps.check(syncinterchange.EntityWorkLog, workLog.SourceID); err != nil {
			return maps.flat, imported, "work_log", err
		}
		taskID, err := maps.resolveOptional(syncinterchange.EntityTask, workLog.TaskSourceID, "work_log", "task_source_id")
		if err != nil {
			return maps.flat, imported, "work_log", err
		}
		created, err := st.CreateWorkLog(ctx, model.CreateWorkLog{
			TaskID:    taskID,
			AgentName: workLog.AgentName,
			EventType: workLog.EventType,
			Summary:   workLog.Summary,
			CreatedAt: &workLog.CreatedAt,
		})
		if err != nil {
			return maps.flat, imported, "work_log", err
		}
		maps.add(syncinterchange.EntityWorkLog, workLog.SourceID, created.ID)
		imported++
	}

	if escWriter == nil && len(env.Escalations) > 0 {
		// The escalation store is absent on this host; these records cannot be
		// persisted. handleImportInterchange reports the count to the CALLER via
		// interchangeImportUnsupported (result key "unsupported.escalations") — this
		// log is operator telemetry, NOT the caller-visible signal. Keep the two in
		// sync: both are gated on the same escStore-absent condition.
		slog.Default().Warn("interchange import: escalation store unavailable; escalations reported as unsupported and not imported", "count", len(env.Escalations))
	}
	if escWriter != nil {
		for _, esc := range env.Escalations {
			if err := maps.check(syncinterchange.EntityEscalation, esc.SourceID); err != nil {
				return maps.flat, imported, "escalation", err
			}
			taskID, err := maps.resolveRequired(syncinterchange.EntityTask, esc.TaskSourceID, "escalation", "task_source_id")
			if err != nil {
				return maps.flat, imported, "escalation", err
			}
			created, err := escWriter.InsertEscalation(ctx, &escalation.Escalation{
				ID:             esc.SourceID,
				TaskID:         taskID,
				Question:       esc.Question,
				Options:        append([]string(nil), esc.Options...),
				Metadata:       cloneStringMap(esc.Metadata),
				CreatedAt:      esc.CreatedAt,
				ResolvedAt:     esc.ResolvedAt,
				Answer:         esc.Answer,
				ResolvedBy:     esc.ResolvedBy,
				ExecutorName:   esc.ExecutorName,
				ContextSummary: esc.ContextSummary,
				WorktreePath:   esc.WorktreePath,
			})
			if err != nil {
				return maps.flat, imported, "escalation", err
			}
			maps.add(syncinterchange.EntityEscalation, esc.SourceID, created.ID)
			imported++
		}
	}

	for _, dep := range env.TaskDependencies {
		if err := maps.check(syncinterchange.EntityTaskDependency, dep.SourceID); err != nil {
			return maps.flat, imported, "task_dependency", err
		}
		taskID, err := maps.resolveRequired(syncinterchange.EntityTask, dep.TaskSourceID, "task_dependency", "task_source_id")
		if err != nil {
			return maps.flat, imported, "task_dependency", err
		}
		dependsOnTaskID, err := maps.resolveRequired(syncinterchange.EntityTask, dep.DependsOnTaskSourceID, "task_dependency", "depends_on_task_source_id")
		if err != nil {
			return maps.flat, imported, "task_dependency", err
		}
		created, err := svcs.entity.TaskDeps.AddDependency(ctx, model.CreateTaskDependency{
			TaskID:          taskID,
			DependsOnTaskID: dependsOnTaskID,
		})
		if err != nil {
			return maps.flat, imported, "task_dependency", err
		}
		maps.add(syncinterchange.EntityTaskDependency, dep.SourceID, created.ID)
		imported++
	}

	for _, dep := range env.ReleaseDependencies {
		if err := maps.check(syncinterchange.EntityReleaseDependency, dep.SourceID); err != nil {
			return maps.flat, imported, "release_dependency", err
		}
		releaseID, err := maps.resolveRequired(syncinterchange.EntityRelease, dep.ReleaseSourceID, "release_dependency", "release_source_id")
		if err != nil {
			return maps.flat, imported, "release_dependency", err
		}
		dependsOnReleaseID, err := maps.resolveRequired(syncinterchange.EntityRelease, dep.DependsOnReleaseSourceID, "release_dependency", "depends_on_release_source_id")
		if err != nil {
			return maps.flat, imported, "release_dependency", err
		}
		created, err := svcs.entity.ReleaseDeps.AddDependency(ctx, model.CreateReleaseDependency{
			ReleaseID:          releaseID,
			DependsOnReleaseID: dependsOnReleaseID,
		})
		if err != nil {
			return maps.flat, imported, "release_dependency", err
		}
		maps.add(syncinterchange.EntityReleaseDependency, dep.SourceID, created.ID)
		imported++
	}

	// Knowledge edges are imported in a single pass AFTER every other entity.
	// This is provably safe only because of a load-bearing invariant: a
	// knowledge relationship endpoint never references ANOTHER knowledge
	// relationship (knowledge edges connect domain entities — project, release,
	// epic, journey, task, design, decision, work_log, escalation — never each
	// other). If that invariant ever breaks (knowledge->knowledge edges added),
	// the single-pass import would silently fail on a non-topological ordering
	// (forward reference) or a self-referential edge, because the referenced
	// edge's target ID is not yet (or never, for self-reference) in
	// maps.byType[EntityKnowledge]. We enforce the invariant explicitly here so
	// the failure is a clear, early, documented rejection rather than an opaque
	// dangling-reference error — and so the day someone introduces a
	// knowledge->knowledge edge, they are forced to choose a robust strategy
	// (e.g. Remap pre-mint or topological ordering) rather than shipping a
	// latent ordering bug.
	for _, rel := range env.Knowledge {
		if err := maps.check(syncinterchange.EntityKnowledge, rel.SourceID); err != nil {
			return maps.flat, imported, "knowledge", err
		}
		if !syncinterchange.ValidEntityType(rel.FromType) {
			return maps.flat, imported, "knowledge", invalidInterchange("%s has unsupported from_type %q", "knowledge", rel.FromType)
		}
		if !syncinterchange.ValidEntityType(rel.ToType) {
			return maps.flat, imported, "knowledge", invalidInterchange("%s has unsupported to_type %q", "knowledge", rel.ToType)
		}
		if rel.FromType == syncinterchange.EntityKnowledge || rel.ToType == syncinterchange.EntityKnowledge {
			return maps.flat, imported, "knowledge", invalidInterchange(
				"%s edge %q references another knowledge edge (from_type=%q to_type=%q); knowledge->knowledge edges are not supported by single-pass import",
				"knowledge", rel.SourceID, rel.FromType, rel.ToType)
		}
		fromID, err := maps.resolveRequired(rel.FromType, rel.FromSourceID, "knowledge", "from_source_id")
		if err != nil {
			return maps.flat, imported, "knowledge", err
		}
		toID, err := maps.resolveRequired(rel.ToType, rel.ToSourceID, "knowledge", "to_source_id")
		if err != nil {
			return maps.flat, imported, "knowledge", err
		}
		params := model.CreateRelationship{
			SourceID:     fromID,
			SourceType:   string(rel.FromType),
			TargetID:     toID,
			TargetType:   string(rel.ToType),
			RelationType: rel.RelationType,
			Description:  rel.Description,
		}
		var created *model.KnowledgeRelationship
		if rel.RelationType == model.RelationTypeSupersedes {
			restorer, ok := st.(storage.InterchangeRestoreStore)
			if !ok {
				return maps.flat, imported, "knowledge", fmt.Errorf("active store does not support knowledge interchange restore: %w", model.ErrServiceUnavailable)
			}
			created, err = restorer.RestoreSupersedesRelationship(ctx, params)
		} else {
			created, err = svcs.knowledge.Knowledge.Relate(ctx, params)
		}
		if err != nil {
			return maps.flat, imported, "knowledge", err
		}
		maps.add(syncinterchange.EntityKnowledge, rel.SourceID, created.ID)
		imported++
	}

	return maps.flat, imported, "interchange", nil
}

func newInterchangeImportMaps() interchangeImportMaps {
	return interchangeImportMaps{
		flat:   syncinterchange.SourceMap{},
		byType: map[syncinterchange.EntityType]syncinterchange.SourceMap{},
	}
}

func (m interchangeImportMaps) check(entityType syncinterchange.EntityType, sourceID string) error {
	if strings.TrimSpace(sourceID) == "" {
		return invalidInterchange("%s source_id is required", entityType)
	}
	if m.byType[entityType] != nil {
		if _, exists := m.byType[entityType][sourceID]; exists {
			return invalidInterchange("duplicate %s source_id %q", entityType, sourceID)
		}
	}
	return nil
}

func (m interchangeImportMaps) add(entityType syncinterchange.EntityType, sourceID, targetID string) {
	if m.byType[entityType] == nil {
		m.byType[entityType] = syncinterchange.SourceMap{}
	}
	m.byType[entityType][sourceID] = targetID
	m.flat[sourceID] = targetID
}

func (m interchangeImportMaps) resolveRequired(entityType syncinterchange.EntityType, sourceID, entity, field string) (string, error) {
	if strings.TrimSpace(sourceID) == "" {
		return "", invalidInterchange("%s %s is required", entity, field)
	}
	targetID := m.byType[entityType][sourceID]
	if targetID == "" {
		return "", invalidInterchange("%s %s has dangling %s reference %q", entity, field, entityType, sourceID)
	}
	return targetID, nil
}

func (m interchangeImportMaps) resolveOptional(entityType syncinterchange.EntityType, sourceID, entity, field string) (string, error) {
	if strings.TrimSpace(sourceID) == "" {
		return "", nil
	}
	return m.resolveRequired(entityType, sourceID, entity, field)
}

func invalidInterchange(format string, args ...any) error {
	return fmt.Errorf(format+": %w", append(args, model.ErrInvalid)...)
}

func importTaskWSJF(score *syncinterchange.TaskWSJF) *model.TaskWSJF {
	if score == nil {
		return nil
	}
	return &model.TaskWSJF{
		WSJFFactors: model.WSJFFactors{UserValue: score.UserValue, TimeCriticality: score.TimeCriticality,
			RiskReduction: score.RiskReduction, JobSize: score.JobSize},
		ScoredBy: score.ScoredBy, ScoredAt: score.ScoredAt,
	}
}
