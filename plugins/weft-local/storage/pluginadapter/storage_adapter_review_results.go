package pluginadapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"wefthq.dev/weft/plugins/weft-local/model"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

// --- ReviewResultStore ---

func (s *StorageAdapter) CreateReviewResult(ctx context.Context, p model.CreateReviewResult) (*model.ReviewResult, error) {
	if p.HasTaskCodeEvidence() {
		return nil, errors.New("task code review evidence must be recorded by code review")
	}
	raw, err := s.send(ctx, "create", entityRequest{Entity: "review_results", Body: p})
	if err != nil {
		return nil, err
	}
	return decodeReviewResultWire(raw, &p)
}

func (s *StorageAdapter) GetReviewResult(ctx context.Context, id string) (*model.ReviewResult, error) {
	raw, err := s.send(ctx, "get", entityRequest{Entity: "review_results", ID: id})
	if err != nil {
		return nil, err
	}
	return decodeReviewResultWire(raw, nil)
}

// GetLatestReviewResult mirrors the embeddedstorage handler's
// release-scoped review lookup; used by the release_shipped gate.
//
// Cloud-mode adapters use the BFF's GetLatestReview surface directly
// (paired with the cloud-side plugin implementation); this
// embedded-storage path is the local-mode equivalent reached by the
// in-process plugin handler.
func (s *StorageAdapter) GetLatestReviewResult(ctx context.Context, releaseID, reviewType string) (*model.ReviewResult, error) {
	if releaseID == "" || reviewType == "" {
		return nil, nil
	}
	// Re-use the standard list pipeline with a {release_id, review_type}
	// filter and take the most recent. The local sqlite path implements
	// this more efficiently via getLatestReviewResult, but the
	// pluginadapter is used by cross-process callers where the round-trip
	// already dominates and re-using the list envelope keeps the wire
	// surface small.
	results, err := s.ListReviewResults(ctx, storage.ReviewResultFilter{
		ReleaseID:  releaseID,
		ReviewType: reviewType,
		Limit:      1,
	})
	if err != nil {
		return nil, err
	}
	if len(results) == 0 {
		return nil, nil
	}
	return &results[0], nil
}

func (s *StorageAdapter) ListReviewResults(ctx context.Context, f storage.ReviewResultFilter) ([]model.ReviewResult, error) {
	raw, err := s.send(ctx, "list", entityRequest{Entity: "review_results", Filter: f})
	if err != nil {
		return nil, err
	}
	return decodeReviewResultListWire(raw)
}

func decodeReviewResultListWire(raw json.RawMessage) ([]model.ReviewResult, error) {
	listData := raw
	var envelope struct {
		Items json.RawMessage `json:"items"`
		Data  json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err == nil {
		if len(envelope.Items) > 0 {
			listData = envelope.Items
		} else if len(envelope.Data) > 0 {
			listData = envelope.Data
		}
	}

	var items []json.RawMessage
	if err := json.Unmarshal(listData, &items); err != nil {
		return nil, fmt.Errorf("decoding review result list: %w", err)
	}

	results := make([]model.ReviewResult, 0, len(items))
	for _, item := range items {
		decoded, err := decodeReviewResultWire(item, nil)
		if err != nil {
			return nil, err
		}
		// Legacy decoding tolerance for malformed rows, not client-side filtering.
		if decoded.ReviewType == "" && decoded.Verdict == "" && decoded.FindingsJSON == "" {
			continue
		}
		results = append(results, *decoded)
	}
	return results, nil
}

func decodeReviewResultWire(raw json.RawMessage, fallback *model.CreateReviewResult) (*model.ReviewResult, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, fmt.Errorf("decoding review result response: %w", err)
	}

	result := &model.ReviewResult{
		ID:           jsonIDString(fields["id"]),
		TaskID:       jsonString(fields["task_id"]),
		ReleaseID:    jsonString(fields["release_id"]),
		ReviewType:   jsonString(fields["review_type"]),
		Verdict:      jsonString(fields["verdict"]),
		FindingsJSON: jsonString(fields["findings_json"]),
		Title:        jsonString(fields["title"]),
		Content:      jsonString(fields["content"]),
		AgentName:    jsonString(fields["agent_name"]),
		SourceSHA:    jsonString(fields["source_sha"]),
		Score:        jsonFloat(fields["score"]),
		CreatedAt:    jsonTime(fields["created_at"]),
		ReviewedAt:   jsonTime(fields["reviewed_at"]),
	}

	if fallback != nil {
		fillReviewResultFallback(result, *fallback)
	}
	if result.ReviewedAt.IsZero() {
		result.ReviewedAt = result.CreatedAt
	}
	return result, nil
}

func fillReviewResultFallback(result *model.ReviewResult, fallback model.CreateReviewResult) {
	if result.TaskID == "" {
		result.TaskID = fallback.TaskID
	}
	if result.ReleaseID == "" {
		result.ReleaseID = fallback.ReleaseID
	}
	if result.ReviewType == "" {
		result.ReviewType = fallback.ReviewType
	}
	if result.Verdict == "" {
		result.Verdict = fallback.Verdict
	}
	if result.FindingsJSON == "" {
		result.FindingsJSON = fallback.FindingsJSON
	}
	if result.Title == "" {
		result.Title = fallback.Title
	}
	if result.Content == "" {
		result.Content = fallback.Content
	}
	if result.AgentName == "" {
		result.AgentName = fallback.AgentName
	}
	if result.SourceSHA == "" {
		result.SourceSHA = fallback.SourceSHA
	}
	if result.Score == 0 {
		result.Score = fallback.Score
	}
}

func jsonString(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return ""
}

func jsonIDString(raw json.RawMessage) string {
	if s := jsonString(raw); s != "" {
		return s
	}
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var n json.Number
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(&n); err == nil {
		return n.String()
	}
	return ""
}

func jsonFloat(raw json.RawMessage) float64 {
	if len(raw) == 0 || string(raw) == "null" {
		return 0
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err == nil {
		return f
	}
	return 0
}

func jsonTime(raw json.RawMessage) time.Time {
	s := jsonString(raw)
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t
}
