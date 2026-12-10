package maintenance

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
)

func readCohortIndex(root *os.Root) (cohortIndex, error) {
	index := cohortIndex{Version: 1, Intents: map[string]Intent{}, Cohorts: map[string]cohortRecord{}}
	file, err := root.Open("index.json")
	if errors.Is(err, os.ErrNotExist) {
		return index, nil
	}
	if err != nil {
		return index, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return index, err
	}
	if !info.Mode().IsRegular() || info.Size() > 8<<20 {
		return index, refuse("", "invalid index file")
	}
	decoder := json.NewDecoder(io.LimitReader(file, 8<<20))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&index); err != nil {
		return index, refuse("", "unreadable index: "+err.Error())
	}
	var extra any
	if err = decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return index, refuse("", "trailing index data")
	}
	if index.Version != 1 || index.Intents == nil || index.Cohorts == nil {
		return index, refuse("", "unsupported index")
	}
	for id, intent := range index.Intents {
		if id == "" || intent.ID != id || intent.Digest == "" || len(intent.Interests) == 0 {
			return index, refuse(id, "incomplete intent")
		}
		for _, i := range intent.Interests {
			if !storedInterestValid(i) || len(i.Sources) == 0 {
				return index, refuse(id, "incomplete intent interest")
			}
		}
	}
	for id, record := range index.Cohorts {
		if id == "" || record.ID != id || record.Nonce == "" || record.PID <= 0 || record.Identity.StartedAt.IsZero() || record.Role == "" || len(record.Interests) == 0 {
			return index, refuse("", "incomplete cohort")
		}
		// A legacy positive count is still denial evidence, never a completed row.
		if record.Finished && (!record.Closing || record.Pending || record.InFlight != 0) {
			return index, refuse("", "incoherent finished cohort")
		}
		for _, i := range record.Interests {
			if !storedInterestValid(i) {
				return index, refuse("", "incomplete cohort interest")
			}
		}
	}
	return index, nil
}
func storedInterestValid(i Interest) bool {
	if !filepath.IsAbs(i.Root) {
		return false
	}
	for _, alias := range i.Aliases {
		if !filepath.IsAbs(alias) {
			return false
		}
	}
	for _, source := range i.Sources {
		if source == "" {
			return false
		}
	}
	return true
}
