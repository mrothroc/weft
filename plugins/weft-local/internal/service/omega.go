package service

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

const (
	OmegaWindow         = 30 * 24 * time.Hour
	OmegaMinimumSamples = 5
)

type categoryGroup struct {
	labels map[string]bool
	count  int64
}

type omegaPopulation struct {
	score  daemonproto.OmegaScore
	passes int64
	groups map[string]*categoryGroup
}

// Keep provider-defined types distinct. Missing classification is not evidence of similarity.
func omegaCategories(violations []gate.Violation) (string, map[string]bool) {
	labels := map[string]bool{}
	for _, v := range violations {
		label := strings.ToLower(strings.TrimSpace(v.Type))
		if label != "" && label != string(gate.CategoryUnclassified) {
			labels[label] = true
		}
	}
	key, _ := json.Marshal(slices.Sorted(maps.Keys(labels)))
	return string(key), labels
}

func (p *omegaPopulation) add(r *GateEvaluationAudit, key string, labels map[string]bool) {
	p.score.VerdictCount++
	if r.Attempt == 1 {
		p.score.FirstAttemptCount++
		if r.Passed {
			p.passes++
		}
	}
	if r.Passed || len(labels) == 0 {
		return
	}
	p.score.SampleSize++
	if p.groups[key] == nil {
		p.groups[key] = &categoryGroup{labels: labels}
	}
	p.groups[key].count++
}

func chooseTwo(n int64) int64 { return n * (n - 1) / 2 }

func (p *omegaPopulation) finish(ctx context.Context) (daemonproto.OmegaScore, error) {
	s := p.score
	if s.FirstAttemptCount > 0 {
		rate := float64(p.passes) / float64(s.FirstAttemptCount)
		s.FirstAttemptPassRate = &rate
	}
	s.Stable = s.SampleSize >= OmegaMinimumSamples
	s.Pairs = chooseTwo(s.SampleSize)
	if s.Pairs == 0 {
		return s, nil
	}
	// Identical sets contribute one per pair. Compare distinct sets once,
	// weighting by the number of evaluations represented by each.
	keys := slices.Sorted(maps.Keys(p.groups))
	var sum float64
	for i, key := range keys {
		a := p.groups[key]
		sum += float64(chooseTwo(a.count))
		for _, other := range keys[:i] {
			if err := ctx.Err(); err != nil {
				return s, err
			}
			b := p.groups[other]
			intersection := 0
			for label := range a.labels {
				if b.labels[label] {
					intersection++
				}
			}
			union := len(a.labels) + len(b.labels) - intersection
			sum += float64(a.count*b.count) * float64(intersection) / float64(union)
		}
	}
	s.Omega = sum / float64(s.Pairs)
	return s, nil
}

type evaluationKey struct {
	task, id string
	legacy   bool
}
type omegaEvidence struct {
	engine, model, effort, gate, categories string
	attempt                                 int
	passed                                  bool
}

func eligibleOmegaVerdict(r *GateEvaluationAudit) bool {
	if r == nil || r.Attempt < 1 || strings.TrimSpace(r.Engine) == "" || strings.TrimSpace(r.GateName) == "" {
		return false
	}
	switch r.Outcome {
	case executor.GateEvaluationOutcomePassed:
		return r.Passed && (r.EvaluatedPass == nil || *r.EvaluatedPass)
	case executor.GateEvaluationOutcomeRejected:
		return !r.Passed
	}
	return false
}

type omegaEvaluations map[evaluationKey]omegaEvidence

// Replays do not increase support. Conflicting evidence makes the snapshot unusable.
func (seen omegaEvaluations) observe(task string, r *GateEvaluationAudit, key string) (bool, error) {
	id := evaluationKey{task: task, id: r.EvaluationID}
	if id.id == "" {
		id.id = r.ProgressID
		id.legacy = true
	}

	data := omegaEvidence{r.Engine, r.Model, r.Effort, r.GateName, key, r.Attempt, r.Passed}
	if prev, ok := seen[id]; ok {
		if prev != data {
			return false, fmt.Errorf("conflicting gate evaluation at progress %s", r.ProgressID)
		}
		return false, nil
	}
	seen[id] = data
	return true, nil
}

type omegaKey struct{ engine, model, effort, gate string }

func (k omegaKey) population(project string) *omegaPopulation {
	return &omegaPopulation{score: daemonproto.OmegaScore{ProjectID: project, Model: k.model, Effort: k.effort, GateName: k.gate}, groups: map[string]*categoryGroup{}}
}

// EngineOmega reads receipts in one snapshot. No task state or audit is changed.
func (s *TaskService) EngineOmega(ctx context.Context, q daemonproto.MetricsParams, since, now time.Time) (map[string]daemonproto.EngineMetrics, error) {
	if s.deps.Audit.Progress == nil {
		return nil, fmt.Errorf("gate evaluation audit store unavailable")
	}
	if q.ProjectID != "" && s.deps.Process.ProjectStore != nil {
		if _, err := s.deps.Process.ProjectStore.GetProject(ctx, q.ProjectID); err != nil {
			if errors.Is(err, model.ErrNotFound) {
				return nil, fmt.Errorf("project %s not found: %w", q.ProjectID, model.ErrNotFound)
			}
			return nil, fmt.Errorf("load project %s: %w", q.ProjectID, err)
		}
	}
	groups := map[omegaKey]*omegaPopulation{}
	// Keep a separate scalar for readers that cannot enumerate groups. Never
	// widen its effort, even when a missing model calls for an engine rollup.
	summaries := map[string]*omegaPopulation{}
	summary := func(engine string) *omegaPopulation {
		if summaries[engine] == nil {
			summaries[engine] = omegaKey{engine, q.Model, q.Effort, q.GateName}.population(q.ProjectID)
		}
		return summaries[engine]
	}
	if q.Engine != "" {
		summary(q.Engine)
	}
	list := q.Model == "" || q.Effort == ""
	err := storage.ReadTx(ctx, s.deps.Audit.Progress, func(tx storage.Store) error {
		seen := omegaEvaluations{}
		filter := storage.TaskProgressFilter{ProjectID: q.ProjectID, LoggedAfter: since, Limit: 512}
		for {
			rows, err := tx.ListTaskProgress(ctx, filter)
			if err != nil {
				return err
			}
			for _, row := range rows {
				if err := ctx.Err(); err != nil {
					return err
				}
				if row.LoggedAt.After(now) {
					return nil
				}
				r, err := decodeGateAudit(row, row.TaskID)
				if err != nil {
					return err
				}
				if !eligibleOmegaVerdict(r) {
					continue
				}
				key, labels := omegaCategories(r.Violations)
				fresh, err := seen.observe(row.TaskID, r, key)
				if err != nil {
					return err
				}
				if !fresh {
					continue
				}
				if q.Effort != "" && q.Effort != r.Effort ||
					q.Engine != "" && q.Engine != r.Engine ||
					q.Model != "" && (q.Model != r.Model || q.GateName != r.GateName) {
					continue
				}
				scalar := summary(r.Engine)
				if q.Effort == r.Effort {
					scalar.add(r, key, labels)
				}
				if list {
					k := omegaKey{r.Engine, r.Model, r.Effort, r.GateName}
					if groups[k] == nil {
						groups[k] = k.population(q.ProjectID)
					}
					groups[k].add(r, key, labels)
				}
			}
			if len(rows) < filter.Limit {
				return nil
			}
			filter.Offset += len(rows)
		}
	})
	if err != nil {
		return nil, err
	}
	out := map[string]daemonproto.EngineMetrics{}
	for engine, p := range summaries {
		score, err := p.finish(ctx)
		if err != nil {
			return nil, err
		}
		out[engine] = daemonproto.EngineMetrics{OmegaScore: score}
	}
	for k, p := range groups {
		score, err := p.finish(ctx)
		if err != nil {
			return nil, err
		}
		entry := out[k.engine]
		entry.Groups = append(entry.Groups, score)
		out[k.engine] = entry
	}
	for _, entry := range out {
		slices.SortFunc(entry.Groups, func(a, b daemonproto.OmegaScore) int {
			return cmp.Or(cmp.Compare(a.Model, b.Model), cmp.Compare(a.Effort, b.Effort), cmp.Compare(a.GateName, b.GateName))
		})
	}
	return out, nil
}
