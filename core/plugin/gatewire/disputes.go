package gatewire

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"unicode"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
)

const disputeCount = 4

// DecodeDisputes checks the submission's wire shape. The runner verifies
// finding references against the preceding evaluation.
func DecodeDisputes(raw json.RawMessage) ([]executor.GateDispute, error) {
	var disputes []executor.GateDispute
	if jsonstrict.Decode(raw, &disputes, jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes), jsonstrict.WithMaxDepth(8)) != nil ||
		len(disputes) == 0 || len(disputes) > disputeCount {
		return nil, errors.New("disputes must contain one to four valid dispute objects")
	}

	// The typed decode treats null as an absent optional field. The wire
	// contract admits omission and rejects explicit null inside a dispute.
	decoder := json.NewDecoder(bytes.NewReader(raw))
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil || token == nil {
			return nil, errors.New("disputes cannot contain null fields")
		}
	}
	for _, d := range disputes {
		evaluation, index, _ := strings.Cut(d.FindingRef, "/")
		if evaluation == "" || index == "" || index[0] == '0' ||
			strings.ContainsFunc(index, func(r rune) bool { return r < '0' || r > '9' }) ||
			!disputeText(d.Claim, 1024) || len(d.Evidence) == 0 || len(d.Evidence) > disputeCount {
			return nil, errors.New("invalid dispute finding reference, claim, or evidence count")
		}
		for _, evidence := range d.Evidence {
			if !validDisputeEvidence(evidence) {
				return nil, errors.New("invalid dispute evidence reference")
			}
		}
	}
	return disputes, nil
}

func disputeText(value string, maxBytes int) bool {
	return len(value) <= maxBytes && strings.TrimSpace(value) != "" && !strings.ContainsRune(value, 0)
}

func validDisputeEvidence(e executor.GateDisputeEvidence) bool {
	if !disputeText(e.Path, 512) || strings.ContainsFunc(e.Path, unicode.IsControl) ||
		e.Line < 1 || (e.EndLine != nil && (*e.EndLine < e.Line || *e.EndLine-e.Line >= 100)) {
		return false
	}
	if filepath.IsAbs(e.Path) {
		d := e.Dependency
		return d != nil && disputeText(d.ID, 256) && disputeText(d.Revision, 256) &&
			disputeText(d.Path, 512) && filepath.IsLocal(d.Path) && !strings.ContainsFunc(d.Path, unicode.IsControl)
	}
	return e.Dependency == nil && filepath.IsLocal(e.Path)
}
