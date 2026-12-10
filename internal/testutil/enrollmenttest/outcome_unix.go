//go:build unix

package enrollmenttest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

type ConcurrentResult struct {
	Out, Diag, Cause []byte
	Err              error
}

// This is test-overlay evidence, not a public error message. Joined preserves
// error-tree topology; Errno and State come from typed errors in the producer.
type ConcurrentCause struct {
	Type, State, Kind string
	Errno             uint64
	Joined, Truncated bool
	Children          []ConcurrentCause
}

func CheckConcurrentOutcome(results []ConcurrentResult) (Result, error) {
	var winner Result
	if len(results) != 2 {
		return winner, errors.New("expected two enrollment results")
	}
	successes := 0
	for i, r := range results {
		if bytes.Contains(r.Cause, []byte("admission identity not found")) || bytes.Contains(r.Cause, []byte("sqlite: 261")) {
			return winner, fmt.Errorf("process %d retained a forbidden genesis cause: %s", i+1, r.Cause)
		}
		if r.Err != nil {
			return winner, fmt.Errorf("both enrollments must succeed; process %d failed: %v stderr=%s", i+1, r.Err, r.Diag)
		}
		var got Result
		if len(r.Diag) != 0 || json.Unmarshal(r.Out, &got) != nil || got.IssuerID == "" || got.IssuerEpoch == "" {
			return winner, fmt.Errorf("process %d returned an invalid success: %s %s", i+1, r.Out, r.Diag)
		}
		if successes > 0 && (winner.IssuerID != got.IssuerID || winner.IssuerEpoch != got.IssuerEpoch) {
			return winner, errors.New("concurrent enrollment minted different identities")
		}
		winner = got
		successes++
	}
	if successes != 2 {
		return winner, errors.New("both enrollments must succeed")
	}
	return winner, nil
}
