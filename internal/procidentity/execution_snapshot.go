package procidentity

import (
	"context"
	"errors"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/timefmt"
)

type rawCensusRow struct {
	identity execproc.ProcessIdentity
	birth    time.Time
	err      error
}

type rawCensusSnapshot struct {
	rows     []rawCensusRow
	topology []execproc.ProcessIdentity
	// nil coverage means a complete native kernel table (Darwin). Linux must
	// independently read every required PID, including enumeration omissions.
	coverage      map[int]bool
	foreignErrors bool
	visibility    func(context.Context, []execproc.ProcessIdentity) error
}

type nativeCensusSource struct{}

var nativeProcessSampler = execproc.NewProcessCensusSampler(nativeCensusSource{})

func (ExecutionProbe) ProcessCensusSampler() *execproc.ProcessCensusSampler {
	return nativeProcessSampler
}
func (nativeCensusSource) Snapshot(ctx context.Context, scopes []execproc.ProcessCensusScope) (execproc.ProcessCensusSnapshot, error) {
	return executionSnapshot(ctx, scopes)
}

func (s *rawCensusSnapshot) Census(ctx context.Context, scope execproc.ProcessCensusScope) ([]execproc.ProcessIdentity, error) {
	return s.project(execproc.WithProcessCensusScope(ctx, scope), timefmt.Format)
}

// project does not turn filtering into ownership authority. It preserves raw
// validation failures, and core still validates each candidate's parent chain.
func (s *rawCensusSnapshot) project(ctx context.Context, format func(time.Time) string) ([]execproc.ProcessIdentity, error) {
	scope, scoped := execproc.CensusScopeFromContext(ctx)
	if scoped {
		if err := validCensusScope(scope); err != nil {
			return nil, err
		}
		if s.coverage != nil {
			for _, id := range append([]execproc.ProcessIdentity{scope.Leader}, scope.Owned...) {
				if !s.coverage[id.PID] {
					return nil, execproc.ErrCensusScopeStale
				}
			}
		}
	}
	expanded, err := censusDescendantScope(ctx, s.topology)
	if err != nil {
		return nil, err
	}
	// Raw comparisons avoid formatting retained identities on every tick.
	retained := make(map[int]execproc.ProcessIdentity, len(scope.Owned)+1)
	births := make(map[int]time.Time, len(scope.Owned)+1)
	if scoped {
		for _, id := range append([]execproc.ProcessIdentity{scope.Leader}, scope.Owned...) {
			if birth, err := timefmt.Parse(id.Birth); err == nil && len(id.Birth) == 30 && id.Birth[19] == '.' && id.Birth[29] == 'Z' {
				retained[id.PID] = id
				births[id.PID] = birth
			}
		}
	}
	var result []execproc.ProcessIdentity
	for _, row := range s.rows {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		foreign := foreignCensusRow(expanded, row.identity)
		if row.err != nil {
			if errors.Is(row.err, ErrProcessGone) || (s.foreignErrors && foreign) {
				continue
			}
			return nil, row.err
		}
		if foreign {
			continue
		}
		id := row.identity
		if birth, ok := births[id.PID]; ok && birth.Equal(row.birth) {
			id.Birth = retained[id.PID].Birth
		} else {
			id.Birth = format(row.birth)
		}
		result = append(result, id)
	}
	if s.visibility != nil {
		if err := s.visibility(ctx, result); err != nil {
			return nil, err
		}
	}
	return result, nil
}
