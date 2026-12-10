package executor

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
)

func (r *effectGraphReader) verifyOwnedObjects(ctx context.Context, ws *Workspace, format string) ([]string, error) {
	root := ws.RootDir
	branch := ws.ManagedIdentity.Branch
	width := 2 * effectObjectHash(format).Size()
	head, tip, err := r.readOwnedRefTargets(ctx, root, branch, width)
	if err != nil {
		return nil, err
	}
	reflog, err := r.readInventoryInput(ctx, root, nil, "reflog", "show", "--format=%H", branch)
	if err != nil {
		return nil, err
	}
	base := ws.ManagedIdentity.BaseCommit
	tips, err := effectObjectIDs(tip + "\n" + reflog)
	if err != nil {
		return nil, err
	}
	commits := make(map[string]string)
	for _, oid := range slices.Concat(tips, []string{base, head, tip}) {
		if !effectHex(oid, width) {
			return nil, errors.New("invalid owned commit ID")
		}
		commits[oid] = "commit"
	}

	roots := []string{base, head, tip}
	err = verifyEffectLooseCheckout(ctx, r.verifiedLoose, commits, roots, width)
	if errors.Is(err, errEffectLooseProofUnavailable) {
		err = r.verifyGitCheckout(ctx, root, format, commits, roots, width)
	}
	if err != nil {
		return nil, err
	}
	// The object-store fence alone cannot see a move between two held IDs.
	afterHead, afterTip, err := r.readOwnedRefTargets(ctx, root, branch, width)
	if err != nil {
		return nil, err
	}
	if head != afterHead || tip != afterTip {
		return nil, errEffectStoreChanged
	}
	return tips, nil
}

func (r *effectGraphReader) verifyGitCheckout(ctx context.Context, root, format string, commits map[string]string, roots []string, width int) error {
	trees, err := r.verifyEffectBatch(ctx, root, format, commits)
	if err != nil {
		return err
	}
	contents := make(map[string]string)
	for _, oid := range roots {
		tree := trees[oid]
		if _, seen := contents[tree]; seen {
			continue
		}
		contents[tree] = "tree"
		data, err := r.readInventoryInput(ctx, root, nil, "ls-tree", "-r", "-t", "-z", tree, "--")
		if err != nil {
			return err
		}
		if data != "" && !strings.HasSuffix(data, "\x00") {
			return errors.New("incomplete owned tree listing")
		}
		for row := range strings.SplitSeq(strings.TrimSuffix(data, "\x00"), "\x00") {
			if data == "" {
				break
			}
			metadata, _, ok := strings.Cut(row, "\t")
			fields := strings.Fields(metadata)
			if !ok || len(fields) != 3 || !effectHex(fields[2], width) {
				return errors.New("invalid owned tree entry")
			}
			mode, kind, child := fields[0], fields[1], fields[2]
			if mode == "160000" && kind == "commit" {
				continue // Submodule objects reside in a different repository.
			}
			switch {
			case mode == "040000" && kind == "tree":
			case (mode == "100644" || mode == "100755" || mode == "120000") && kind == "blob":
			default:
				return errors.New("invalid owned tree entry type")
			}
			if prior := contents[child]; prior != "" && prior != kind {
				return errors.New("inconsistent owned tree entry type")
			}
			contents[child] = kind
		}
	}
	if _, err := r.verifyEffectBatch(ctx, root, format, contents); err != nil {
		return err
	}
	return nil
}

var errEffectLooseProofUnavailable = errors.New("owned object needs Git lookup")

// The storage census has already authenticated each of these object bodies.
// Walk their tree edges within that same fenced view. Missing cached bodies
// request Git's existing lookup (including virtual objects and packed stores).
func verifyEffectLooseCheckout(ctx context.Context, loose map[string]effectLooseObject, commits map[string]string, roots []string, width int) error {
	if loose == nil {
		return errEffectLooseProofUnavailable
	}
	trees := make(map[string]string, len(commits))
	for id := range commits {
		if err := ctx.Err(); err != nil {
			return err
		}
		object, ok := loose[id]
		if !ok || object.payload == nil {
			return errEffectLooseProofUnavailable
		}
		tree := effectCommitTreeID(object.payload, width)
		if object.kind != "commit" || tree == "" {
			return errors.New("invalid owned commit tree")
		}
		trees[id] = tree
	}
	type edge struct{ oid, kind string }
	pending := make([]edge, 0, len(roots))
	for _, id := range roots {
		pending = append(pending, edge{trees[id], "tree"})
	}
	seen := make(map[edge]bool)
	for len(pending) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		next := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if seen[next] {
			continue
		}
		seen[next] = true
		object, ok := loose[next.oid]
		if !ok || (next.kind == "tree" && object.payload == nil) {
			return errEffectLooseProofUnavailable
		}
		if object.kind != next.kind {
			return errors.New("owned object unreadable or wrong type")
		}
		if next.kind != "tree" {
			continue
		}
		for data := object.payload; len(data) > 0; {
			mode, row, ok := bytes.Cut(data, []byte{' '})
			name, tail, end := bytes.Cut(row, []byte{0})
			if !ok || !end || len(name) == 0 || bytes.ContainsRune(name, '/') || len(tail) < width/2 {
				return errors.New("invalid owned tree entry")
			}
			id := hex.EncodeToString(tail[:width/2])
			data = tail[width/2:]
			switch string(mode) {
			case "40000":
				pending = append(pending, edge{id, "tree"})
			case "100644", "100755", "120000":
				pending = append(pending, edge{id, "blob"})
			case "160000":
				// Submodule objects reside in a different repository.
			default:
				// Git owns the interpretation of legacy raw tree modes.
				return errEffectLooseProofUnavailable
			}
		}
	}
	return nil
}

func effectCommitTreeID(prefix []byte, width int) string {
	if len(prefix) != 6+width || string(prefix[:5]) != "tree " || prefix[len(prefix)-1] != '\n' {
		return ""
	}
	id := string(prefix[5 : len(prefix)-1])
	if !effectHex(id, width) {
		return ""
	}
	return id
}

func (r *effectGraphReader) readOwnedRefTargets(ctx context.Context, root, branch string, width int) (string, string, error) {
	data, err := r.readInventoryInput(ctx, root, nil, "rev-parse", "--revs-only", "HEAD", branch, "--")
	if err != nil {
		return "", "", err
	}
	ids := strings.Split(strings.TrimSuffix(data, "\n"), "\n")
	if len(ids) != 2 || !effectHex(ids[0], width) || !effectHex(ids[1], width) {
		return "", "", errors.New("invalid owned ref targets")
	}
	return ids[0], ids[1], nil
}

func (r *effectGraphReader) verifyEffectBatch(ctx context.Context, root, format string, objects map[string]string) (map[string]string, error) {
	ids := make([]string, 0, len(objects))
	for oid := range objects {
		ids = append(ids, oid)
	}
	slices.Sort(ids)
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd, _, stderr := effectGitCommand(child, r.snapshot.git, root, localOnlyGitEnv(r.snapshot.env),
		"--no-replace-objects", "-c", "core.commitGraph=false", "-c", "core.multiPackIndex=false", "cat-file", "--batch")
	cmd.Stdin = strings.NewReader(strings.Join(ids, "\n") + "\n")
	reader, writer := io.Pipe()
	defer func() { _ = reader.Close() }()
	cmd.Stdout = writer
	done := make(chan error, 1)
	go func() {
		err := cmd.Run()
		_ = writer.Close()
		done <- err
	}()
	trees, readErr := readEffectBatch(reader, format, ids, objects)
	if readErr != nil {
		cancel()
		_ = reader.Close()
	}
	waitErr := <-done
	if ctx.Err() != nil || (readErr == nil && (waitErr != nil || !stderr.Complete() || stderr.Truncated() || stderr.String() != "")) {
		return nil, errors.Join(effectCommandFailure(ctx, cmd, stderr, waitErr, false), ctx.Err())
	}
	return trees, readErr
}

func readEffectBatch(reader io.Reader, format string, ids []string, objects map[string]string) (map[string]string, error) {
	in := bufio.NewReader(reader)
	buffer := make([]byte, 64<<10)
	trees := make(map[string]string)
	for _, id := range ids {
		line, err := in.ReadSlice('\n')
		if err != nil {
			return nil, errors.New("incomplete owned object response")
		}
		fields := strings.Fields(string(line))
		if len(fields) != 3 || fields[0] != id || fields[1] != objects[id] {
			return nil, errors.New("owned object unreadable or wrong type")
		}
		n, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil || n < 0 || fields[2] != strconv.FormatInt(n, 10) {
			return nil, errors.New("invalid owned object size")
		}
		h := effectObjectHash(format)
		_, _ = fmt.Fprintf(h, "%s %d\x00", fields[1], n)
		payload := &io.LimitedReader{R: in, N: n}
		if fields[1] == "commit" {
			prefix := make([]byte, 6+2*h.Size())
			if _, err := io.ReadFull(payload, prefix); err != nil {
				return nil, errors.New("invalid owned commit tree")
			}
			tree := effectCommitTreeID(prefix, 2*h.Size())
			if tree == "" {
				return nil, errors.New("invalid owned commit tree")
			}
			trees[id] = tree
			_, _ = h.Write(prefix)
		}
		if _, err := io.CopyBuffer(h, payload, buffer); err != nil || payload.N != 0 {
			return nil, errors.New("incomplete owned object contents")
		}
		if hex.EncodeToString(h.Sum(nil)) != id {
			return nil, errors.New("owned object hash mismatch")
		}
		if last, err := in.ReadByte(); err != nil || last != '\n' {
			return nil, errors.New("invalid owned object framing")
		}
	}
	if _, err := in.ReadByte(); err != io.EOF {
		return nil, errors.New("unexpected owned object response")
	}
	return trees, nil
}
