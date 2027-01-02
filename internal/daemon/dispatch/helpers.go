package dispatch

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sort"
	"strings"
	"time"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/knowledge"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/executor"
)

// ResolveModelName validates a requested name against the supplied catalog.
func (s *Service) ResolveModelName(ctx context.Context, modelName string) (string, error) {
	modelName = strings.TrimSpace(modelName)
	if modelName == "" {
		return "", nil
	}

	var models []string
	var err error
	if s.deps.ModelCatalog != nil {
		models, err = s.deps.ModelCatalog(ctx)
	}
	if err != nil {
		return "", fmt.Errorf("failed to validate model %q: %w", modelName, err)
	}
	if len(models) == 0 {
		return modelName, nil
	}

	catalog := normalizeCatalogModelNames(models)
	if len(catalog) == 0 {
		return modelName, nil
	}

	for _, candidate := range catalog {
		if candidate == modelName {
			return modelName, nil
		}
	}

	if strings.Contains(modelName, "/") {
		return "", invalidModelError(modelName, catalog, nil)
	}

	var aliasMatches []string
	for _, candidate := range catalog {
		if catalogBareName(candidate) == modelName {
			aliasMatches = append(aliasMatches, candidate)
		}
	}

	switch len(aliasMatches) {
	case 1:
		return aliasMatches[0], nil
	case 0:
		return "", invalidModelError(modelName, catalog, nil)
	default:
		return "", invalidModelError(modelName, catalog, aliasMatches)
	}
}

func normalizeCatalogModelNames(models []string) []string {
	seen := make(map[string]struct{}, len(models))
	names := make([]string, 0, len(models))
	for _, model := range models {
		model = strings.TrimSpace(model)
		if model == "" {
			continue
		}
		if _, ok := seen[model]; ok {
			continue
		}
		seen[model] = struct{}{}
		names = append(names, model)
	}
	sort.Strings(names)
	return names
}

func catalogBareName(model string) string {
	if idx := strings.LastIndex(model, "/"); idx >= 0 && idx+1 < len(model) {
		return model[idx+1:]
	}
	return model
}

func invalidModelError(modelName string, catalog []string, exactSuggestions []string) error {
	suggestions := modelSuggestions(modelName, catalog, exactSuggestions)
	if len(suggestions) == 0 {
		return fmt.Errorf("invalid model %q; available models: %s", modelName, strings.Join(catalog, ", "))
	}
	return fmt.Errorf("invalid model %q; did you mean: %s", modelName, strings.Join(suggestions, ", "))
}

func modelSuggestions(modelName string, catalog []string, exactSuggestions []string) []string {
	if len(exactSuggestions) > 0 {
		return uniqueModelSuggestions(exactSuggestions)
	}

	query := strings.ToLower(strings.TrimSpace(modelName))
	if query == "" {
		return nil
	}

	type scoredSuggestion struct {
		name  string
		score int
	}

	scored := make([]scoredSuggestion, 0, len(catalog))
	for _, candidate := range catalog {
		candidateLower := strings.ToLower(candidate)
		bareLower := strings.ToLower(catalogBareName(candidate))
		score := -1

		switch {
		case candidateLower == query || bareLower == query:
			score = 0
		case strings.Contains(candidateLower, query) || strings.Contains(bareLower, query):
			score = 1
		case strings.Contains(query, bareLower):
			score = 2
		default:
			dist := min(levenshteinDistance(query, candidateLower), levenshteinDistance(query, bareLower))
			if dist <= max(2, len(query)/3) {
				score = 10 + dist
			}
		}

		if score >= 0 {
			scored = append(scored, scoredSuggestion{name: candidate, score: score})
		}
	}

	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score < scored[j].score
		}
		return scored[i].name < scored[j].name
	})

	limit := min(len(scored), 5)
	if limit == 0 {
		limit = min(len(catalog), 5)
		return uniqueModelSuggestions(catalog[:limit])
	}
	names := make([]string, 0, limit)
	for i := 0; i < limit; i++ {
		names = append(names, scored[i].name)
	}
	return uniqueModelSuggestions(names)
}

func uniqueModelSuggestions(items []string) []string {
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if _, ok := seen[item]; ok {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	return out
}

func levenshteinDistance(a, b string) int {
	if a == b {
		return 0
	}
	if len(a) == 0 {
		return len(b)
	}
	if len(b) == 0 {
		return len(a)
	}

	prev := make([]int, len(b)+1)
	curr := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}

	for i := 1; i <= len(a); i++ {
		curr[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 0
			if a[i-1] != b[j-1] {
				cost = 1
			}
			curr[j] = min(
				prev[j]+1,
				curr[j-1]+1,
				prev[j-1]+cost,
			)
		}
		prev, curr = curr, prev
	}

	return prev[len(b)]
}

// projectWorkflowLookupError distinguishes a provider lookup failure from a
// local workflow definition error.
type projectWorkflowLookupError struct{ error }

func (e *projectWorkflowLookupError) Unwrap() error { return e.error }

// selectTaskWorkflow selects the active file tier before the task project's
// configured process. Missing sources return an empty name; invalid files fail
// closed, without falling through to the project lookup.
func (s *Service) selectTaskWorkflow(ctx context.Context, taskID string) (string, error) {
	if s.deps.ProcessResolver != nil {
		active, err := s.deps.ProcessResolver.ActiveProjectWorkflow()
		if err != nil {
			return "", err
		}
		if active != nil {
			return active.Definition.Name, nil
		}
	}
	if s.deps.Hydration != nil && s.deps.Hydration.Lifecycle != nil {
		name, err := s.deps.Hydration.Lifecycle.ProjectProcessNameForTask(ctx, taskID)
		if err != nil {
			return "", &projectWorkflowLookupError{err}
		}
		return name, nil
	}
	return "", nil
}

// ResolveWorkflowSpec builds a WorkflowEnqueueSpec for the given process name
// by resolving the process definition through the ProcessResolver. This
// avoids hardcoded domain states and supports any registered process.
//
// It also returns the RESOLVED definition's name (ProcessDefinition.Name), which
// is the identity of the workflow the spec was built from. Callers pass that
// value on to applyPluginStartState rather than resolving a second time: ADR
// 0009 reads the workflow file at call time, so two reads can in principle
// disagree, and the agreement check exists precisely to stop two resolutions
// disagreeing. Note that the returned name is often NOT the requested
// workflowName: a tier-1/tier-2 project file wins inside the loader and a
// provider entry may declare a name different from its key.
func (s *Service) ResolveWorkflowSpec(workflowName string) (*WorkflowEnqueueSpec, string, error) {
	if s.deps.ProcessResolver == nil {
		return nil, "", fmt.Errorf("process resolver not configured")
	}

	resolved, err := s.deps.ProcessResolver.Resolve(workflowName)
	if err != nil {
		return nil, "", err
	}

	def := resolved.Definition

	// Extract target state from the process definition's terminal states.
	terminals := def.TerminalStates()
	if len(terminals) == 0 {
		return nil, "", fmt.Errorf("process %q has no terminal states", workflowName)
	}

	// The start state is now the definition's initial state, unconditionally.
	// The host no longer infers a start state from task status: any non-initial
	// start state is supplied by the caller from the plugin's
	// workflow_start_state answer (ADR 0015).
	spec := &WorkflowEnqueueSpec{
		ProcessName:    workflowName,
		ProcessYAML:    string(resolved.RawYAML),
		StageOverrides: resolved.StageOverrides.Clone(),
		StartState:     def.Initial,
		TargetState:    terminals[0],
	}

	return spec, def.Name, nil
}

// ApplyPluginStartState asks the active plugin where the workflow should start
// and writes the answer onto spec. ADR 0015: the host does NOT infer a start
// state from task status, and it does not fall back to one.
//
// Explicit provider unavailability receives bounded read retries. Other failures
// refuse immediately, and exhausted retries refuse. There is no fallback to
// task status for any of them.
//
// # WHY IT ALSO CHECKS WHICH WORKFLOW WAS MAPPED
//
// The host resolved this workflow to enqueue it; the plugin resolved a
// workflow to answer the mapping. Until the answer says which definition it
// came from, nothing forces those to be the same one, and a start state that is
// meaningful in another workflow reaches a lease whose own process YAML does not
// declare it — the worker then refuses the dispatch. The plugin reports the
// identity of the definition it mapped against, and the host refuses unless that
// identity is the one it is enqueuing. "Cannot be shown to agree" is a refusal:
// a report that is missing or empty cannot be evaluated, so it is refused rather
// than passed.
//
// The comparison is between RESOLVED names, never requested ones. A tier-1/tier-2
// project file wins inside the loader on both sides regardless of the name
// either side asked for, and a provider entry may declare a name different from
// its key, so the requested name is not a reliable proxy for what was resolved.
//
// The enqueuedProcess argument is the RESOLVED definition's name, taken from the
// SAME resolveWorkflowSpec call that built spec. It is passed in rather than
// re-resolved here: a second call-time read of the workflow file could in
// principle resolve to something else, which is the two-resolution defect class
// this check exists to close.
func (s *Service) ApplyPluginStartState(ctx context.Context, spec *WorkflowEnqueueSpec, enqueuedProcess, taskID, status string, recordedState *string) error {
	return s.applyPluginStartState(ctx, spec, enqueuedProcess, taskID, status, recordedState, nil)
}

func (s *Service) applyPluginStartState(ctx context.Context, spec *WorkflowEnqueueSpec, enqueuedProcess, taskID, status string, recordedState *string, p *PreparedDispatch) error {
	freshAdhoc := p != nil && p.parked == nil
	allow := freshAdhoc && recordedState == nil && SchedulerSelectionFromContext(ctx) == nil &&
		p.input.Reconcile == nil && !p.input.ClaimHandoff.Valid() && s.deps.Adhoc != nil &&
		s.deps.Adhoc.ExecutionSettingsVersion == coreexecutor.ExecutionSettingsVersion && s.deps.Adhoc.ClaimReporting
	if s.deps.WorkflowStartStateResolver == nil {
		// This host cannot ask. Do NOT refuse, do NOT match the status: leave
		// the definition initial and DISCLOSE that no ask was made.
		slog.WarnContext(ctx, WorkflowStartStateDisclosure(WorkflowStartResolverUnavailable, taskID, nil),
			"task_id", taskID, "start_state", spec.StartState)
		return nil
	}

	answer, err := retryWorkflowStartState(ctx, s.deps.WorkflowStartStateResolver, WorkflowStartStateRequest{
		FreshAdhoc:    freshAdhoc,
		AllowRecovery: allow,
		Scheduler:     SchedulerSelectionFromContext(ctx),
		TaskID:        taskID,
		Status:        &status,
		RecordedState: recordedState,
	})
	if err != nil {
		outcome, ok := ClassifyWorkflowStartStateError(err)
		if !ok {
			return fmt.Errorf("workflow_start_state failed for task %s: %w", taskID, err)
		}
		switch outcome {
		case WorkflowStartEntryDeclined:
			return err
		case WorkflowStartProviderUnavailable:
			return fmt.Errorf("workflow_start_state provider unavailable for task %s: %w", taskID, err)
		case WorkflowStartTaskNotFound:
			return fmt.Errorf("workflow_start_state task not found for task %s: %w", taskID, err)
		}
		return errors.New(WorkflowStartStateDisclosure(outcome, taskID, err))
	}

	if strings.TrimSpace(answer.StartState) == "" {
		return fmt.Errorf("workflow_start_state returned an empty start state for task %s; refusing to keep the definition initial", taskID)
	}

	if err := CheckStartStateProcessAgreement(taskID, enqueuedProcess, answer.ProcessName); err != nil {
		return err
	}

	if answer.EntryChecked {
		def, err := spec.EffectiveDefinition()
		if err != nil {
			return err
		}
		if state, ok := def.States[answer.StartState]; !ok || state.Terminal {
			return fmt.Errorf("invalid ad hoc workflow entry %q", answer.StartState)
		}
	}
	if allow && answer.RecoveryEnabled {
		p.recoverable = true
		if r := answer.Recovery; r != nil {
			a := r.Publication
			def, e := spec.EffectiveDefinition()
			if e != nil {
				return e
			}
			st := def.States[answer.StartState]
			if !answer.EntryChecked || answer.Source != daemonproto.WorkflowStartSourceProviderResume || r.Updated.IsZero() ||
				r.Scope.TaskRef != taskID || r.Scope.StoreID != p.storeID || r.Scope.SourceRoot != p.input.Root || r.Scope.Audience != s.deps.Adhoc.TaskOwner ||
				r.FailureID == "" || a.Binding.TaskRef != taskID || a.Binding.Actor == "" || a.Binding.RunID == "" ||
				a.Binding.WorkflowDigest != fmt.Sprintf("%x", sha256.Sum256([]byte(spec.ProcessYAML))) ||
				st.Execution == nil || st.Execution.IndependentOf != a.Binding.Stage ||
				r.Crash.Stage != answer.StartState || r.Crash.Anchor != a.Binding.Stage || def.States[a.Binding.Stage].ArtifactHook == nil {
				return coreexecutor.ErrContinuityBindingMismatch
			}
			if err := checkSourceOverrides(ctx, s.journalAt(p.storeRoot), a.Binding.RunID, spec); err != nil {
				return err
			}
			p.recovery = r
		}
	} else if answer.Recovery != nil {
		return coreexecutor.ErrContinuityBindingMismatch
	}
	spec.StartState = answer.StartState
	slog.InfoContext(ctx, "workflow_start_state resolved",
		"task_id", taskID, "start_state", spec.StartState, "source", answer.Source, "process", enqueuedProcess)
	return nil
}

// CheckStartStateProcessAgreement refuses a start state whose reported process
// is not the process being enqueued. It is a free function so the rule has ONE
// definition shared by the enqueue and redispatch paths (both call
// applyPluginStartState) and can be exercised directly.
func CheckStartStateProcessAgreement(taskID, enqueuedProcess, reportedProcess string) error {
	if reportedProcess == "" {
		return fmt.Errorf("workflow_start_state for task %s did not report which workflow it mapped against; the host cannot show the start state belongs to process %q, so it refused rather than enqueue a start state derived from an unconfirmed workflow", taskID, enqueuedProcess)
	}
	if reportedProcess != enqueuedProcess {
		return fmt.Errorf("workflow_start_state for task %s answered about process %q but the host is enqueuing process %q; refusing to enqueue a start state derived from another workflow", taskID, reportedProcess, enqueuedProcess)
	}
	return nil
}

// UploadWithRetry wraps WorkspaceUploader.Upload with a provider-neutral retry
// loop. Classification is owned by the active workspace provider: an error that
// implements RetryableUploadError drives the loop — immediate retries skip the
// backoff (the provider refreshed a credential/destination), and non-immediate
// retries wait with exponential backoff + jitter (transient transport error).
// ErrWorkspaceTooLarge and any error that does not request a retry bail
// immediately. The host string-matches no provider transport details.
func UploadWithRetry(ctx context.Context, uploader WorkspaceUploader, taskID, projectRoot string) (*daemonproto.WorkspaceUploadResult, error) {
	var lastErr error
	backoff := uploadInitialBackoff

	for attempt := 0; attempt <= uploadMaxRetries; attempt++ {
		if attempt > 0 {
			// Check context before retry.
			if err := ctx.Err(); err != nil {
				return nil, fmt.Errorf("upload cancelled before retry attempt %d: %w", attempt+1, err)
			}

			if _, immediate := uploadRetryClass(lastErr); immediate {
				// Immediate retry — the provider can recover at once (e.g. it
				// refreshed an expired credential or destination).
				slog.Info("workspace upload: provider requested immediate retry",
					"task_id", taskID,
					"attempt", attempt+1,
				)
			} else {
				// Transient error: wait with exponential backoff + jitter.
				jitteredBackoff := JitterDuration(backoff)
				slog.Info("workspace upload: transient error, retrying after backoff",
					"task_id", taskID,
					"attempt", attempt+1,
					"backoff", jitteredBackoff,
				)
				select {
				case <-ctx.Done():
					return nil, fmt.Errorf("upload cancelled during backoff: %w", ctx.Err())
				case <-time.After(jitteredBackoff):
				}
				// Increase backoff for next iteration.
				backoff = time.Duration(float64(backoff) * uploadBackoffMultiplier)
				if backoff > uploadMaxBackoff {
					backoff = uploadMaxBackoff
				}
			}
		}

		result, err := uploader.Upload(ctx, taskID, projectRoot)
		if err == nil {
			if attempt > 0 {
				slog.Info("workspace upload: succeeded after retry",
					"task_id", taskID,
					"attempt", attempt+1,
				)
			}
			return result, nil
		}

		// Non-retryable errors: bail immediately.
		if errors.Is(err, ErrWorkspaceTooLarge) {
			return nil, err
		}

		if retry, _ := uploadRetryClass(err); !retry {
			return nil, err
		}

		lastErr = err
	}

	return nil, fmt.Errorf("workspace upload failed after %d attempts", uploadMaxRetries+1)
}

// uploadRetryClass extracts the neutral retry classification an upload error
// carries via RetryableUploadError. Errors that do not implement the contract
// are not retried.
func uploadRetryClass(err error) (retry, immediate bool) {
	var classified RetryableUploadError
	if errors.As(err, &classified) {
		return classified.UploadRetry()
	}
	return false, false
}

func (s *Service) hydrateKnowledgeContext(ctx context.Context, taskID string, quest *executor.Quest) error {
	if s.deps.Hydration == nil || s.deps.Hydration.KnowledgeSearch == nil || quest == nil {
		return nil
	}

	queryTerms := extractEnqueueKnowledgeTerms(strings.TrimSpace(quest.Task.Title + " " + quest.Task.Description))
	if len(queryTerms) == 0 {
		return nil
	}

	projectID := ""
	if s.deps.Hydration.Lifecycle != nil && taskID != "" {
		task, err := s.deps.Hydration.Lifecycle.Get(ctx, taskID)
		if err != nil {
			return fmt.Errorf("resolve task project for knowledge hydration: %w", err)
		}
		if task != nil {
			projectID = task.ProjectID
		}
	}

	// Search with a combined query (top terms joined) rather than per-term
	// to get server-side relevance ranking when available. Cap at 5 results
	// to keep the quest spec lean — the executor can use `weft knowledge search`
	// for deeper context at runtime.
	const maxKnowledgeResults = 5
	query := strings.Join(queryTerms, " ")
	result, err := s.deps.Hydration.KnowledgeSearch(ctx, query, projectID, maxKnowledgeResults)
	if err != nil {
		return fmt.Errorf("search knowledge: %w", err)
	}
	if result == nil {
		return nil
	}

	// Server filters empty rationales and enforces the limit.
	// Client just maps the results.
	relevant := make([]knowledge.ContextItem, 0, len(result.Items))
	for _, item := range result.Items {
		if item.ID == "" || item.Title == "" {
			continue
		}
		relevant = append(relevant, knowledge.ContextItem{
			ID:        item.ID,
			Kind:      item.Kind,
			Title:     item.Title,
			Summary:   item.Snippet,
			Relevance: item.Score,
		})
	}

	if len(relevant) > 0 {
		quest.Context.Knowledge = relevant
	}
	return nil
}

func extractEnqueueKnowledgeTerms(text string) []string {
	stop := map[string]bool{
		"the": true, "a": true, "an": true, "and": true, "or": true,
		"for": true, "in": true, "on": true, "to": true, "of": true,
		"is": true, "it": true, "be": true, "as": true, "at": true,
		"by": true, "from": true, "with": true, "that": true, "this": true,
		"not": true, "are": true, "was": true, "will": true, "can": true,
		"has": true, "had": true, "have": true, "do": true, "does": true,
		"all": true, "each": true, "every": true, "both": true,
		"implement": true, "create": true, "add": true, "new": true,
		"update": true, "delete": true, "remove": true, "set": true,
		"use": true, "using": true, "via": true, "into": true,
		"should": true, "must": true, "need": true, "needs": true,
		"which": true, "when": true, "where": true, "how": true,
		"also": true, "other": true, "more": true, "some": true,
	}

	words := strings.Fields(strings.ToLower(text))
	seen := make(map[string]bool)
	terms := make([]string, 0, len(words))

	for _, w := range words {
		w = strings.Trim(w, ".,;:!?()[]{}\"'`<>/")
		if len(w) < 3 || stop[w] || seen[w] {
			continue
		}
		seen[w] = true
		terms = append(terms, w)
	}

	if len(terms) > 10 {
		terms = terms[:10]
	}
	return terms
}

// JitterDuration returns zero for base <= 0, otherwise a random duration in [base/2, base/2+base).
// This prevents thundering herd when multiple uploads retry simultaneously.
func JitterDuration(base time.Duration) time.Duration {
	if base <= 0 {
		return 0
	}
	half := base / 2
	return half + time.Duration(rand.Int64N(int64(base)))
}

const (
	uploadMaxRetries        = 2
	uploadInitialBackoff    = 500 * time.Millisecond
	uploadMaxBackoff        = 5 * time.Second
	uploadBackoffMultiplier = 2.0
)
