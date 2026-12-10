package executor

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"wefthq.dev/weft/core/gitcompat"
)

const (
	// effectAttributionVersion names the snapshot-footprint rule (v1). The rule
	// itself is defined with the version dispatch in
	// workspace_external_effect_authority.go.
	effectAttributionVersion = effectAttributionVersionV1
	maxStrictReadAttempts    = 3
)

var errEffectAggregateLimit = errors.New("object observation aggregate limit exceeded")

// A phase owns one aggregate budget, shared by all its object queries.
type effectGraphReader struct {
	expectedRoot, expectedCommon string
	snapshot                     *effectSnapshot
	objectDirs                   []string
	verifiedLoose                map[string]effectLooseObject
	strictFootprint              bool
	unverifiedCensus             bool
	graphDeadline                error
	attributionErrors            []error
	hasNonAbsentUnknown          bool
	objectBytes                  int
	incomplete                   bool
	graphs                       map[string]effectGraphResult
	unattributedChanges          []ExternalRefChange
	unknownChanges               []ExternalRefChange
}

func (r *effectGraphReader) read(ctx context.Context, root string, args ...string) (string, error) {
	return r.readInput(ctx, root, nil, args...)
}

func (r *effectGraphReader) readInput(ctx context.Context, root string, input io.Reader, args ...string) (string, error) {
	env := localOnlyGitEnv(r.snapshot.env)
	if err := gitcompat.Check(ctx, r.snapshot.git, root, env); err != nil {
		return "", effectProbeFailure(err)
	}
	data, err := effectGitInput(ctx, r.snapshot.git, root, env, input, append([]string{"--no-replace-objects"}, args...)...)
	r.objectBytes += len(data)
	if r.objectBytes > effectAggregateLimit {
		return "", errEffectAggregateLimit
	}
	return data, err
}

// Git resolves object paths; no replacement, shallow or promised graph is complete.
func (r *effectGraphReader) identity(ctx context.Context, root string) (string, string, error) {
	digest, format, dirs, err := r.identityWithDirs(ctx, root)
	r.objectDirs = dirs
	return digest, format, err
}

func (r *effectGraphReader) identityWithDirs(ctx context.Context, root string) (string, string, []string, error) {
	// These modes emit one line each, in argv order. Keep them in the same
	// subprocess so the identity fence does not pay six Git startups per read.
	data, err := r.read(ctx, root, "rev-parse", "--path-format=absolute", "--git-common-dir",
		"--show-object-format", "--is-shallow-repository", "--git-path", "info/grafts",
		"--git-path", "shallow", "--git-path", "objects")
	if err != nil {
		return "", "", nil, r.describeIdentityFailure(ctx, root, err)
	}
	fields := strings.Split(strings.TrimSuffix(data, "\n"), "\n")
	if len(fields) != 6 {
		return "", "", nil, errors.New("incomplete object repository identity")
	}
	for _, path := range []string{fields[0], fields[3], fields[4], fields[5]} {
		if !filepath.IsAbs(path) {
			return "", "", nil, errors.New("object repository path unavailable")
		}
	}
	common, err := filepath.EvalSymlinks(fields[0])
	if err != nil {
		return "", "", nil, errors.New("object repository identity unavailable")
	}
	if root == r.expectedRoot && common != r.expectedCommon {
		return "", "", nil, errors.New("attribution common directory changed")
	}
	format := fields[1]
	if format != "sha1" && format != "sha256" {
		return "", "", nil, errors.New("object format unavailable")
	}
	if fields[2] != "false" {
		return "", "", nil, errors.New("incomplete shallow graph")
	}
	config, err := r.read(ctx, root, "config", "--includes", "--local", "--list")
	if err != nil {
		return "", "", nil, err
	}
	if hasPromisorConfig(config) {
		return "", "", nil, errors.New("promised object graph unsupported")
	}
	for _, path := range fields[3:5] {
		info, err := os.Lstat(path)
		if err == nil && (!info.Mode().IsRegular() || info.Size() != 0) {
			return "", "", nil, errors.New("substituted object graph unsupported")
		}
		if err != nil && !os.IsNotExist(err) {
			return "", "", nil, errors.New("graph metadata unavailable")
		}
	}
	objects := fields[5]
	seen := map[string]bool{}
	var observations, dirs []string
	var visit func(string) error
	visit = func(path string) error {
		canonical, e := filepath.EvalSymlinks(path)
		if e != nil {
			return errors.New("alternate object directory unavailable")
		}
		if seen[canonical] {
			return nil
		}
		if len(seen) >= effectDestinationLimit {
			return errors.New("too many alternate object directories")
		}
		seen[canonical] = true
		info, e := os.Stat(canonical)
		if e != nil || !info.IsDir() {
			return errors.New("object directory unavailable")
		}
		data, e := readEffectFile(filepath.Join(canonical, "info", "alternates"), effectAdvertisementLimit, false)
		if e != nil && !os.IsNotExist(e) {
			return errors.New("alternate object metadata unavailable")
		}
		if len(data) > effectAdvertisementLimit {
			return errors.New("alternate metadata exceeded byte limit")
		}
		r.objectBytes += len(data)
		if r.objectBytes > effectAggregateLimit {
			return errEffectAggregateLimit
		}
		dirs = append(dirs, canonical)
		observations = append(observations, canonical, string(data))
		for _, alternate := range strings.Split(string(data), "\n") {
			if alternate == "" {
				continue
			}
			if strings.ContainsAny(alternate, "\"\r\x00") {
				return errors.New("unsupported alternate spelling")
			}
			if !filepath.IsAbs(alternate) {
				alternate = filepath.Join(canonical, alternate)
			}
			if e := visit(alternate); e != nil {
				return e
			}
		}
		return nil
	}
	if err := visit(objects); err != nil {
		return "", "", nil, err
	}
	return effectDigest([]any{common, format, observations}), format, dirs, nil
}

// A normal nonzero exit from the batched query does not identify a field.
// Replay the legacy reads in order for diagnosis only. Keep the batched
// command's original facts, and never accept evidence from the replay.
func (r *effectGraphReader) describeIdentityFailure(ctx context.Context, root string, failure error) error {
	if !effectIdentityNonzeroExit(failure) {
		return failure
	}
	for _, probe := range []struct {
		args    []string
		message string
	}{
		{args: []string{"--path-format=absolute", "--git-common-dir"}},
		{args: []string{"--show-object-format"}, message: "object format unavailable"},
		{args: []string{"--is-shallow-repository"}, message: "incomplete shallow graph"},
	} {
		_, err := r.read(ctx, root, append([]string{"rev-parse"}, probe.args...)...)
		if err == nil {
			continue
		}
		if probe.message != "" && effectIdentityNonzeroExit(err) {
			return effectDiagnosticMessage(failure, probe.message)
		}
		break
	}
	return failure
}

func effectIdentityNonzeroExit(err error) bool {
	var facts *GitObservationError
	return errors.As(err, &facts) && facts.Status == "exited" && facts.ExitCode != nil && *facts.ExitCode > 0
}

func effectObjectIDs(data string) ([]string, error) {
	ids := strings.Fields(data)
	for _, id := range ids {
		if !validResultObjectID(id) {
			return nil, errors.New("invalid object observation")
		}
	}
	sort.Strings(ids)
	return ids, nil
}

func (r *effectGraphReader) inventory(ctx context.Context, root string) ([]string, string, string, error) {
	return r.scan(ctx, root, "object_inventory", "cat-file", "--batch-all-objects", "--batch-check=%(objectname)")
}

// Object integrity does not require the separate ref-database verification,
// which mistakes a sibling allocator's transient branch lock for bad ref content.
// Fsck still refuses missing/corrupt objects and dangling or malformed refs.
func (r *effectGraphReader) integrity(ctx context.Context, root string) error {
	return r.integrityWithView(ctx, root, nil, nil)
}

func (r *effectGraphReader) integrityWithView(ctx context.Context, root string, objectDirs []string, viewBefore *effectObjectStoreView) error {
	references, err := gitcompat.Supports(ctx, r.snapshot.git, root, r.snapshot.env, gitcompat.FsckReferencesSwitchVersion)
	if err != nil {
		return effectProbeFailure(err)
	}
	args := []string{"fsck", "--full", "--strict", "--no-reflogs", "--no-dangling", "--no-progress"}
	if references {
		args = append(args, "--no-references")
	}
	_, err = r.read(ctx, root, args...)
	if err == nil || root != r.expectedRoot || r.expectedCommon == "" || ctx.Err() != nil {
		return err
	}
	// If packs or loose objects moved while fsck walked the store, return
	// immediately without holding weft-worktree.lock so scan() can re-verify
	// identity, log the movement retry, and rerun unlocked.
	if viewBefore != nil && len(objectDirs) > 0 {
		if viewAfter, viewErr := snapshotObjectStoreView(objectDirs); viewErr == nil {
			if moved, _ := objectStoreViewMoved(viewBefore, viewAfter); moved {
				return err
			}
		}
	}
	// Fsck also reads every sibling worktree's administration, which Git writes
	// and removes in several steps. Weft's allocator and remover hold the
	// common-directory lock across those steps, so one run under that lock is
	// the verdict: it still demands a clean full check, and a writer outside
	// the lock is still refused. Only the attributed repository is locked; a
	// destination's repository is never written to.
	unlock, lockErr := lockWorktreeCommonDirectory(ctx, r.expectedCommon)
	if lockErr != nil {
		if errors.Is(lockErr, context.DeadlineExceeded) {
			return effectTimedRead(ctx, "repository_lock", lockErr)
		}
		return err
	}
	defer unlock()
	_, err = r.read(ctx, root, args...)
	return err
}

func strictReadLimitExceeded(err error) bool {
	if errors.Is(err, errEffectAggregateLimit) {
		return true
	}
	var gitErr *GitObservationError
	return errors.As(err, &gitErr) && gitErr.Status == "output_limit"
}

func (r *effectGraphReader) retryAfterObjectStoreMovement(ctx context.Context, root, readName string, attempt int, idBefore, formatBefore string, viewBefore *effectObjectStoreView, readErr error) bool {
	if ctx.Err() != nil || strictReadLimitExceeded(readErr) || attempt >= maxStrictReadAttempts {
		slog.Warn("external effect strict git read", "read", readName, "attempt", attempt, "max_attempts", maxStrictReadAttempts, "outcome", "failed", "movement", "none")
		return false
	}
	idAfter, formatAfter, dirsAfter, idErr := r.identityWithDirs(ctx, root)
	if idErr != nil || idAfter != idBefore || formatAfter != formatBefore {
		slog.Warn("external effect strict git read", "read", readName, "attempt", attempt, "max_attempts", maxStrictReadAttempts, "outcome", "failed", "movement", "identity_changed")
		return false
	}
	viewAfter, viewErr := snapshotObjectStoreView(dirsAfter)
	if viewErr != nil {
		slog.Warn("external effect strict git read", "read", readName, "attempt", attempt, "max_attempts", maxStrictReadAttempts, "outcome", "failed", "movement", "unavailable")
		return false
	}
	moved, kind := objectStoreViewMoved(viewBefore, viewAfter)
	if !moved {
		slog.Warn("external effect strict git read", "read", readName, "attempt", attempt, "max_attempts", maxStrictReadAttempts, "outcome", "failed", "movement", "none")
		return false
	}
	slog.Warn("external effect strict git read", "read", readName, "attempt", attempt, "max_attempts", maxStrictReadAttempts, "outcome", "retry_after_movement", "movement", kind)
	return true
}

func (r *effectGraphReader) scanOnce(ctx context.Context, root string, objectDirs []string, viewBefore *effectObjectStoreView, args ...string) ([]string, error) {
	data, err := r.read(ctx, root, args...)
	if err != nil {
		return nil, err
	}
	ids, err := effectObjectIDs(data)
	if err != nil {
		return nil, err
	}
	if err := r.integrityWithView(ctx, root, objectDirs, viewBefore); err != nil {
		return nil, err
	}
	return ids, nil
}

// Enumeration and traversal share one completeness and integrity contract.
func (r *effectGraphReader) scan(ctx context.Context, root, readName string, args ...string) ([]string, string, string, error) {
	var ids []string
	identity, format, err := r.strictStoreRead(ctx, root, readName,
		func(_ string, _ string, dirs []string, view *effectObjectStoreView) error {
			var err error
			ids, err = r.scanOnce(ctx, root, dirs, view, args...)
			return err
		})
	if err != nil {
		return nil, "", "", err
	}
	return ids, identity, format, nil
}

// Strict scans and the changed-advertisement footprint use the same movement
// evidence and attempt budget. The baseline and equal postcheck keep their
// own census fence and do not use this retry.
func (r *effectGraphReader) strictStoreRead(ctx context.Context, root, readName string, read func(identity, format string, dirs []string, view *effectObjectStoreView) error) (string, string, error) {
	for attempt := 1; attempt <= maxStrictReadAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return "", "", err
		}
		idBefore, format, dirsBefore, err := r.identityWithDirs(ctx, root)
		if err != nil {
			return "", "", err
		}
		viewBefore, err := snapshotObjectStoreView(dirsBefore)
		if err != nil {
			return "", "", err
		}
		readErr := read(idBefore, format, dirsBefore, viewBefore)
		if readErr != nil {
			if r.retryAfterObjectStoreMovement(ctx, root, readName, attempt, idBefore, format, viewBefore, readErr) {
				continue
			}
			return "", "", readErr
		}
		after, _, _, err := r.identityWithDirs(ctx, root)
		if err != nil {
			return "", "", effectDiagnosticMessage(err, "object repository changed during observation")
		}
		if after != idBefore {
			return "", "", errors.New("object repository changed during observation")
		}
		slog.Info("external effect strict git read", "read", readName, "attempt", attempt, "max_attempts", maxStrictReadAttempts, "outcome", "ok")
		return idBefore, format, nil
	}
	return "", "", errors.New("strict object observation attempts exhausted")
}

func localEffectDestination(destination string) string {
	if filepath.IsAbs(destination) {
		return destination
	}
	if strings.HasPrefix(destination, "file://") {
		u, err := url.Parse(destination)
		if err == nil && u.User == nil && u.RawQuery == "" && u.Fragment == "" && (u.Host == "" || u.Host == "localhost") && filepath.IsAbs(u.Path) {
			return u.Path
		}
	}
	return ""
}

func (r *effectGraphReader) closure(ctx context.Context, root, oid, format string) ([]string, error) {
	ids, _, actualFormat, err := r.scan(ctx, root, "target_closure", "rev-list", "--objects", "--no-object-names", oid, "--")
	if err != nil {
		return nil, err
	}
	if actualFormat != format {
		return nil, errors.New("object graph format mismatch")
	}
	return ids, nil
}

// verifyAbsentTarget positively establishes that oid is absent from root's
// local object store without fetching or copying objects. It returns
// *EffectCommitTargetAbsentError only when rev-list exited non-zero,
// `cat-file -e <oid>` exited 1, strict `fsck` passed, repository identity
// was unchanged, and the object-store view did not move across the probe.
// Deadlines/cancellations propagate so callers preserve timeout diagnostics;
// any other failure returns nil.
func (r *effectGraphReader) verifyAbsentTarget(ctx context.Context, root, oid, format string, closureErr error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(closureErr, context.DeadlineExceeded) {
		return closureErr
	}
	if !validResultObjectID(oid) || (format == "sha1" && len(oid) != 40) || (format == "sha256" && len(oid) != 64) {
		return nil
	}
	var revListFacts *GitObservationError
	if !errors.As(closureErr, &revListFacts) || revListFacts.Subcommand != "rev-list" || revListFacts.Status != "exited" {
		return nil
	}
	idBefore, actualFormat, dirsBefore, err := r.identityWithDirs(ctx, root)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			return errors.Join(err, ctx.Err())
		}
		return nil
	}
	if actualFormat != format {
		return nil
	}
	viewBefore, err := snapshotObjectStoreView(dirsBefore)
	if err != nil {
		return nil
	}
	_, catErr := r.read(ctx, root, "cat-file", "-e", oid)
	if catErr == nil {
		return nil
	}
	if errors.Is(catErr, context.DeadlineExceeded) || ctx.Err() != nil {
		return errors.Join(catErr, ctx.Err())
	}
	var catFacts *GitObservationError
	if !errors.As(catErr, &catFacts) || catFacts.Status != "exited" || catFacts.ExitCode == nil || *catFacts.ExitCode != 1 {
		return nil
	}
	if fsckErr := r.integrityWithView(ctx, root, dirsBefore, viewBefore); fsckErr != nil {
		if errors.Is(fsckErr, context.DeadlineExceeded) || ctx.Err() != nil {
			return errors.Join(fsckErr, ctx.Err())
		}
		return nil
	}
	idAfter, formatAfter, dirsAfter, err := r.identityWithDirs(ctx, root)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			return errors.Join(err, ctx.Err())
		}
		return nil
	}
	if idAfter != idBefore || formatAfter != format {
		return nil
	}
	viewAfter, err := snapshotObjectStoreView(dirsAfter)
	if err != nil {
		return nil
	}
	if moved, _ := objectStoreViewMoved(viewBefore, viewAfter); moved {
		return nil
	}
	return &EffectCommitTargetAbsentError{OID: oid}
}
