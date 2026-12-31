package e2eutil

import (
	"encoding/json"
	"net/http"
	"strconv"
	"sync/atomic"

	"wefthq.dev/weft/core/result"
)

// WriteReviewGateVerdict echoes the requested binding in a fixture verdict.
func WriteReviewGateVerdict(w http.ResponseWriter, r *http.Request, passed bool) {
	writeReviewGateVerdict(w, r, passed, "quality")
}

// BudgetRejectionHandler rejects every attempt with a distinct provider code.
// Disjoint violation sets keep omega zero even across redispatch, so the
// worker must spend its revision budget before escalating.
func BudgetRejectionHandler() http.Handler {
	var sequence atomic.Uint64
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeReviewGateVerdict(w, r, false, "quality_"+strconv.FormatUint(sequence.Add(1), 10))
	})
}

func writeReviewGateVerdict(w http.ResponseWriter, r *http.Request, passed bool, category string) {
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
			Type:        category,
			Description: "deliberate negative verdict",
			Severity:    "high",
		}}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(verdict)
}
