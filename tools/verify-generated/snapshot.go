package main

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

func captureSource(ctx context.Context, root string, specs []string) (*sourceSnapshot, error) {
	env := baseEnvironment()
	top, err := git(ctx, root, env, nil, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	if filepath.Clean(strings.TrimSpace(string(top))) != root {
		return nil, fmt.Errorf("expected repository root, got %q", root)
	}
	head, err := git(ctx, root, env, nil, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return nil, err
	}
	stages, err := git(ctx, root, env, nil, "ls-files", "--stage", "-z")
	if err != nil {
		return nil, err
	}
	for _, entry := range splitNUL(stages) {
		header, _, ok := strings.Cut(entry, "\t")
		fields := strings.Fields(header)
		if !ok || len(fields) != 3 || fields[2] != "0" {
			return nil, fmt.Errorf("unmerged or invalid index entry %q", entry)
		}
	}
	objects, err := git(ctx, root, env, nil, "rev-parse", "--git-path", "objects")
	if err != nil {
		return nil, err
	}
	objectRoot := strings.TrimSpace(string(objects))
	if !filepath.IsAbs(objectRoot) {
		objectRoot = filepath.Join(root, objectRoot)
	}
	paths, err := git(ctx, root, env, nil, "ls-files", "--cached", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	// Explicit generated selection includes ignored outputs; incidental input selection does not.
	selected, err := git(ctx, root, env, nil, append([]string{"ls-files", "--cached", "--others", "-z", "--"}, specs...)...)
	if err != nil {
		return nil, err
	}
	names := map[string]bool{}
	for _, p := range splitNUL(append(paths, selected...)) {
		names[p] = true
	}
	inputs, err := readStates(root, names, false)
	if err != nil {
		return nil, err
	}
	working, err := readStates(root, nameSet(selected), true)
	if err != nil {
		return nil, err
	}
	return &sourceSnapshot{head: strings.TrimSpace(string(head)), stages: stages, objects: objectRoot, inputs: inputs, working: working}, nil
}
func splitNUL(data []byte) []string {
	var paths []string
	for _, path := range bytes.Split(data, []byte{0}) {
		if len(path) != 0 {
			paths = append(paths, string(path))
		}
	}
	return paths
}
func nameSet(data []byte) map[string]bool {
	set := map[string]bool{}
	for _, p := range splitNUL(data) {
		set[p] = true
	}
	return set
}
func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
func readStates(root string, paths map[string]bool, generated bool) (map[string]fileState, error) {
	result := map[string]fileState{}
	for rel := range paths {
		path := filepath.Join(root, rel)
		if filepath.IsAbs(rel) || !within(root, path) {
			return nil, fmt.Errorf("path escapes snapshot: %q", rel)
		}
		info, err := os.Lstat(path) //nolint:gosec // Git-enumerated path checked lexically within the root before access.
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		mode := info.Mode()
		if mode&os.ModeSymlink != 0 {
			link, err := os.Readlink(path)
			if err != nil {
				return nil, err
			}
			if generated {
				return nil, fmt.Errorf("generated path must be a regular file: %q", rel)
			}
			// The unrelated tracked hook link is inert. Inspected generator trees must stay contained.
			for _, prefix := range []string{"tools/", "plugins/", "core/", "internal/", "docs/", ".weft/", ".github/", "sdlc-contract/"} {
				if strings.HasPrefix(rel, prefix) {
					resolved, err := filepath.EvalSymlinks(path)
					if err != nil || !within(root, resolved) {
						return nil, fmt.Errorf("generator path escapes snapshot: %q", rel)
					}
				}
			}
			result[rel] = fileState{Link: link, Mode: uint32(mode)}
			continue
		}
		if !mode.IsRegular() {
			return nil, fmt.Errorf("unsupported input type: %q", rel)
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return nil, err
		}
		if !within(root, resolved) {
			return nil, fmt.Errorf("input parent escapes snapshot: %q", rel)
		}
		data, err := os.ReadFile(path) //nolint:gosec // Both lexical and resolved containment were checked above.
		if err != nil {
			return nil, err
		}
		result[rel] = fileState{Data: data, Mode: uint32(mode.Perm())}
	}
	return result, nil
}
func copyInputs(root string, inputs map[string]fileState) error {
	if err := os.MkdirAll(root, 0755); err != nil {
		return err
	}
	// Parents are created first; source links are never dereferenced or hard-linked.
	for path, state := range inputs {
		if state.Link != "" {
			continue
		}
		dest := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			return err
		}
		if err := os.WriteFile(dest, state.Data, fs.FileMode(state.Mode)); err != nil {
			return err
		}
	}
	for path, state := range inputs {
		if state.Link == "" {
			continue
		}
		dest := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			return err
		}
		if err := os.Symlink(state.Link, dest); err != nil {
			return err
		}
	}
	return nil
}
func prepareGit(ctx context.Context, root string, saved *sourceSnapshot) error {
	env := baseEnvironment()
	for _, args := range [][]string{{"init", "--template=", "-q"}, {"config", "core.worktree", root}, {"config", "core.hooksPath", "/dev/null"}} {
		if _, err := git(ctx, root, env, nil, args...); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(root, ".git/objects/info/alternates"), []byte(saved.objects+"\n"), 0644); err != nil { //nolint:gosec // root is the invocation-owned temp tree; this fixed metadata path is not copied from the source.
		return err
	}
	if _, err := git(ctx, root, env, nil, "update-ref", "--no-deref", "HEAD", saved.head); err != nil {
		return err
	}
	if _, err := git(ctx, root, env, saved.stages, "update-index", "-z", "--index-info"); err != nil {
		return err
	}
	_, err := git(ctx, root, headEnvironment(root), nil, "read-tree", saved.head)
	return err
}
func headEnvironment(root string) []string {
	return append(baseEnvironment(), "GIT_INDEX_FILE="+filepath.Join(root, ".git/head-index"))
}
func headStates(ctx context.Context, root string, specs []string) (map[string]fileState, error) {
	entries, err := git(ctx, root, headEnvironment(root), nil, append([]string{"ls-files", "--stage", "-z", "--"}, specs...)...)
	if err != nil {
		return nil, err
	}
	result := map[string]fileState{}
	var names, ids []string
	var modes []uint32
	for _, entry := range splitNUL(entries) {
		header, path, ok := strings.Cut(entry, "\t")
		fields := strings.Fields(header)
		if !ok || len(fields) != 3 {
			return nil, fmt.Errorf("invalid HEAD entry %q", entry)
		}
		mode, err := strconv.ParseUint(fields[0], 8, 32)
		if err != nil {
			return nil, err
		}
		if mode != 0100644 && mode != 0100755 {
			return nil, fmt.Errorf("unsupported generated HEAD entry %q", path)
		}
		names = append(names, path)
		ids = append(ids, fields[1])
		modes = append(modes, uint32(mode)&0777)
	}
	if len(ids) == 0 {
		return result, nil
	}
	data, err := git(ctx, root, baseEnvironment(), []byte(strings.Join(ids, "\n")+"\n"), "cat-file", "--batch")
	if err != nil {
		return nil, err
	}
	for i, path := range names {
		header, rest, ok := bytes.Cut(data, []byte{'\n'})
		if !ok {
			return nil, fmt.Errorf("truncated HEAD blob header")
		}
		fields := strings.Fields(string(header))
		if len(fields) != 3 || fields[0] != ids[i] || fields[1] != "blob" {
			return nil, fmt.Errorf("unavailable HEAD blob %q", path)
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil || size < 0 || size >= len(rest) || rest[size] != '\n' {
			return nil, fmt.Errorf("truncated HEAD blob %q", path)
		}
		result[path] = fileState{Data: bytes.Clone(rest[:size]), Mode: modes[i]}
		data = rest[size+1:]
	}
	return result, nil
}
func selectedStates(ctx context.Context, root string, specs []string) (map[string]fileState, error) {
	paths, err := git(ctx, root, baseEnvironment(), nil, append([]string{"ls-files", "--cached", "--others", "-z", "--"}, specs...)...)
	if err != nil {
		return nil, err
	}
	return readStates(root, nameSet(paths), true)
}
func generationEnvironment(root, bin string) ([]string, error) {
	realGo, err := exec.LookPath("go")
	if err != nil {
		return nil, err
	}
	realGo, err = filepath.Abs(realGo)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(bin, 0755); err != nil {
		return nil, err
	}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
	shim := "#!/bin/sh\nexport GOFLAGS=\"${GOFLAGS:+$GOFLAGS }-trimpath\"\nexec " + quote(realGo) + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(shim), 0755); err != nil {
		return nil, err
	}
	var env []string
	for _, v := range baseEnvironment() {
		if !strings.HasPrefix(v, "PATH=") && !strings.HasPrefix(v, "GOFLAGS=") {
			env = append(env, v)
		}
	}
	workspace := filepath.Join(root, "go.work")
	if _, err := os.Stat(workspace); os.IsNotExist(err) {
		workspace = "off"
	} else if err != nil {
		return nil, err
	}
	env = append(env, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "GOFLAGS="+strings.TrimSpace(os.Getenv("GOFLAGS")+" -trimpath"), "PWD="+root, "GOWORK="+workspace)
	return env, nil
}
