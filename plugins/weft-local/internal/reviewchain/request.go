package reviewchain

import (
	"fmt"
	"slices"
	"strings"

	"wefthq.dev/weft/plugins/weft-local/reviewer"
)

// ReleaseScope is everything a release-scoped V1 request binds except the
// reviewer identity, which is resolved per policy entry.
type ReleaseScope struct {
	ProjectID    string
	ReleaseID    string
	BaseRef      string
	HeadCommit   string
	Root         string
	TaskIDs      []string
	Files        []reviewer.File
	Guidance     string
	Focus        string
	PolicySHA256 string
}

// BuildRequest normalizes a release scope into a V1 reviewer request and sets
// input_id with the reviewer package's own digest function. Task IDs and files
// are sorted sets; focus defaults to all before encoding.
func BuildRequest(scope ReleaseScope, identity reviewer.Reviewer) (reviewer.Request, error) {
	tasks, err := sortedUnique(scope.TaskIDs, "task roster")
	if err != nil {
		return reviewer.Request{}, err
	}
	files := slices.Clone(scope.Files)
	slices.SortFunc(files, func(a, b reviewer.File) int { return strings.Compare(a.Path, b.Path) })
	for i := 1; i < len(files); i++ {
		if files[i-1].Path == files[i].Path {
			return reviewer.Request{}, fmt.Errorf("duplicate roster file %q", files[i].Path)
		}
	}
	focus := scope.Focus
	if focus == "" {
		focus = "all"
	}
	request := reviewer.Request{
		Version:      1,
		ProjectID:    scope.ProjectID,
		ReleaseID:    scope.ReleaseID,
		BaseRef:      scope.BaseRef,
		HeadCommit:   scope.HeadCommit,
		Root:         scope.Root,
		Roster:       reviewer.Roster{TaskIDs: tasks, Files: files},
		Guidance:     scope.Guidance,
		Focus:        focus,
		Reviewer:     identity,
		PolicySHA256: scope.PolicySHA256,
	}
	inputID, err := request.Digest()
	if err != nil {
		return reviewer.Request{}, err
	}
	request.InputID = inputID
	return request, nil
}

func sortedUnique(in []string, what string) ([]string, error) {
	out := slices.Clone(in)
	slices.Sort(out)
	for i := 1; i < len(out); i++ {
		if out[i-1] == out[i] {
			return nil, fmt.Errorf("duplicate %s entry %q", what, out[i])
		}
	}
	return out, nil
}
