package service

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/daemon/daemonproto"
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
	engine, model, gate, categories string
	attempt                         int
	passed                          bool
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

	data := omegaEvidence{r.Engine, r.Model, r.GateName, key, r.Attempt, r.Passed}
	if prev, ok := seen[id]; ok {
		if prev != data {
			return false, fmt.Errorf("conflicting gate evaluation at progress %s", r.ProgressID)
		}
		return false, nil
	}
	seen[id] = data
	return true, nil
}

// EngineOmega reads receipts in one snapshot. No task state or audit is changed.
func (s *TaskService) EngineOmega(ctx context.Context, q daemonproto.MetricsParams, since, now time.Time) (map[string]daemonproto.OmegaScore, error) {
	if s.deps.Audit.Progress == nil {
		return nil, fmt.Errorf("gate evaluation audit store unavailable")
	}
	populations := map[string]*omegaPopulation{}
	population := func(engine string) *omegaPopulation {
		if populations[engine] == nil {
			populations[engine] = &omegaPopulation{score: daemonproto.OmegaScore{ProjectID: q.ProjectID, Model: q.Model, GateName: q.GateName}, groups: map[string]*categoryGroup{}}
		}
		return populations[engine]
	}
	if q.Engine != "" {
		population(q.Engine)
	}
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
				if q.Engine != "" && q.Engine != r.Engine || q.Model != "" && (q.Model != r.Model || q.GateName != r.GateName) {
					continue
				}
				population(r.Engine).add(r, key, labels)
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
	out := map[string]daemonproto.OmegaScore{}
	for engine, p := range populations {
		score, err := p.finish(ctx)
		if err != nil {
			return nil, err
		}
		out[engine] = score
	}
	return out, nil
}
