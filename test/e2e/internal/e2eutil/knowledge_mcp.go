package e2eutil

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// newKnowledgeMockBFF creates a mock BFF server that handles the knowledge
// endpoints and returns canned responses. It validates Authorization headers.
// Paths and wire formats match the actual bff.KnowledgeClient implementation:
//   - POST /data/v1/decisions            → wireDecision response
//   - GET  /data/v1/decisions            → wireDecisionList response
//   - POST /data/v1/decisions/relationships → wireRelationship response
//   - GET  /data/v1/decisions/{id}/history  → wireHistoryList response
func NewKnowledgeMockBFF(t *testing.T) *httptest.Server {
	t.Helper()
	return NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Validate auth header.
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "Bearer ") {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "missing or invalid auth"})
			return
		}

		w.Header().Set("Content-Type", "application/json")

		switch {
		// POST /data/v1/decisions/relationships — relate
		case r.Method == http.MethodPost && r.URL.Path == "/data/v1/decisions/relationships":
			_, _ = io.ReadAll(r.Body)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":                 "rel-test-001",
				"parent_decision_id": "dec-001",
				"child_decision_id":  "dec-002",
				"relationship_type":  "supersedes",
				"strength":           0.9,
				"created_at":         "2026-02-19T10:00:00Z",
			})

		// POST /data/v1/decisions — decide
		case r.Method == http.MethodPost && r.URL.Path == "/data/v1/decisions":
			_, _ = io.ReadAll(r.Body)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":                    "dec-test-001",
				"project_id":            "proj-test",
				"title":                 "Test Decision",
				"decision_type":         "architectural",
				"outcome_status":        "proposed",
				"confidence_level":      "high",
				"impact_level":          "high",
				"implementation_status": "pending",
				"raw_json_payload":      `{"description":"Test Description","rationale":"Test rationale","alternatives":["alt-a","alt-b"]}`,
				"created_at":            "2026-02-19T10:00:00Z",
				"updated_at":            "2026-02-19T10:00:00Z",
			})

		// GET /data/v1/decisions/{id}/history — history
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/history"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{
						"id":               "hist-001",
						"decision_id":      "dec-test-001",
						"change_timestamp": "2026-02-19T10:00:00Z",
						"change_type":      "status",
						"change_reason":    "approved",
						"previous_data":    "proposed",
						"created_at":       "2026-02-19T10:00:00Z",
					},
				},
				"total_count": 1,
			})

		// GET /data/v1/decisions — search (and context, which reuses search)
		case r.Method == http.MethodGet && r.URL.Path == "/data/v1/decisions":
			query := r.URL.Query().Get("search_query")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{
						"id":                    "dec-test-001",
						"project_id":            "proj-test",
						"title":                 "Test Decision",
						"decision_type":         "architectural",
						"outcome_status":        "proposed",
						"confidence_level":      "high",
						"impact_level":          "high",
						"implementation_status": "pending",
						"raw_json_payload":      `{"description":"A test decision about architecture"}`,
						"created_at":            "2026-02-19T10:00:00Z",
						"updated_at":            "2026-02-19T10:00:00Z",
					},
				},
				"total_count": 1,
				// Echo query back — used by search tests to verify routing.
				"_query": query,
			})

		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
		}
	}))
}
