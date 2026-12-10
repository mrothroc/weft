package moduleproxy

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// stagedTree uses HEAD when the archive inputs match it. For staged edits, a
// private index and object store produce the prospective tree without writing
// to the source repository's index or object store.
func stagedTree(repo, scratch string) (source string, env []string, revision string, err error) {
	paths := append([]string{"LICENSE", ".gitattributes"}, nested...)
	for _, args := range [][]string{
		{"diff", "--name-only", "-z", "--"},
		{"ls-files", "--others", "--exclude-standard", "-z", "--"},
	} {
		changes, err := git(repo, append(args, paths...)...)
		if err != nil {
			return "", nil, "", err
		}
		if len(changes) != 0 {
			input, _, _ := strings.Cut(string(changes), "\x00")
			return "", nil, "", fmt.Errorf("%w: unstaged publication input %q. Stage the nested changes and run %s", ErrCheckout, input, refreshTarget)
		}
	}
	staged, err := git(repo, append([]string{"diff", "--cached", "--name-only", "-z", "--"}, paths...)...)
	if err != nil {
		return "", nil, "", err
	}
	if len(staged) == 0 {
		head, err := git(repo, "rev-parse", "--verify", "HEAD^{tree}")
		return repo, nil, strings.TrimSpace(string(head)), err
	}
	objects, err := git(repo, "rev-parse", "--path-format=absolute", "--git-path", "objects")
	if err != nil {
		return "", nil, "", err
	}
	format, err := git(repo, "rev-parse", "--show-object-format")
	if err != nil {
		return "", nil, "", err
	}
	index, err := git(repo, append([]string{"ls-files", "--stage", "-z", "--"}, paths...)...)
	if err != nil {
		return "", nil, "", err
	}
	source = filepath.Join(scratch, "tree")
	if err := os.Mkdir(source, 0700); err != nil {
		return "", nil, "", err
	}
	locals, err := git(repo, "rev-parse", "--local-env-vars")
	if err != nil {
		return "", nil, "", err
	}
	local := make(map[string]bool)
	for _, key := range strings.Fields(string(locals)) {
		local[key] = true
	}
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if !local[key] {
			env = append(env, entry)
		}
	}
	env = append(env, "GIT_ALTERNATE_OBJECT_DIRECTORIES="+strconv.Quote(strings.TrimSpace(string(objects))))
	if _, err := gitInput(source, env, nil, "init", "-q", "--template=", "--object-format="+strings.TrimSpace(string(format))); err != nil {
		return "", nil, "", err
	}
	if _, err := gitInput(source, env, index, "update-index", "-z", "--index-info"); err != nil {
		return "", nil, "", err
	}
	tree, err := gitInput(source, env, nil, "write-tree")
	return source, env, strings.TrimSpace(string(tree)), err
}
