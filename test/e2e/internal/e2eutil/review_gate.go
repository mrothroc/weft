package e2eutil

import (
	"encoding/json"
	"net/http"

	"wefthq.dev/weft/core/result"
)

// WriteReviewGateVerdict echoes the requested binding in a fixture verdict.
func WriteReviewGateVerdict(w http.ResponseWriter, r *http.Request, passed bool) {
	var request struct {
		GateName string `json:"gate_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.GateName == "" {
		http.Error(w, "review fixture requires gate_name", http.StatusBadRequest)
		return
	}

	verdict := result.Result{Passed: passed, GateName: request.GateName}
	if !passed {
		verdict.Violations = []result.Violation{{
			Type:        "quality",
			Description: "deliberate negative verdict",
			Severity:    "high",
		}}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(verdict)
}
