package mcp

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"strings"
	"time"

	"wefthq.dev/weft/internal/freshness"
)

// distributionBuild is stamped only by stage-and-build-host. Neither trimpath
// nor a missing checkout is affirmative distribution provenance.
var distributionBuild string

// Development stamps identify make-built hosts; safe native VCS evidence corroborates them.
var developmentBuildRevision string
var developmentBuildModified string
var developmentBuildLinkedSource string

type stalenessDeps struct {
	now                          func() time.Time
	executable                   func() (string, error)
	stat                         func(string) (os.FileInfo, error)
	buildInfo                    func() (*debug.BuildInfo, bool)
	sourceLocation               func() string
	git                          func(context.Context, string) (string, error)
	releaseStamp                 string
	revisionStamp, modifiedStamp string
	linkedStamp                  string
}

func productionStalenessDeps() stalenessDeps {
	return stalenessDeps{
		now: time.Now, executable: os.Executable, stat: os.Stat, buildInfo: debug.ReadBuildInfo,
		sourceLocation: func() string {
			_, file, _, ok := runtime.Caller(0)
			if !ok {
				return ""
			}
			return file
		},
		git: runStalenessGit, releaseStamp: distributionBuild,
		revisionStamp: developmentBuildRevision, modifiedStamp: developmentBuildModified, linkedStamp: developmentBuildLinkedSource,
	}
}

type binaryProvenance struct {
	linked                                           *linkedSource
	invalidLinked                                    bool
	available, distribution, modified                bool
	vcs, revision, sourceRoot                        string
	revisionStamp, modifiedStamp                     string
	vcsPresent, identityDuplicate, modifiedDuplicate bool
	vcsModified                                      string
}

func readBinaryProvenance(d stalenessDeps) binaryProvenance {
	p := binaryProvenance{distribution: d.releaseStamp == "release", revisionStamp: d.revisionStamp, modifiedStamp: d.modifiedStamp}
	if d.linkedStamp != "" {
		p.linked = parseLinkedSource(d.linkedStamp)
		p.invalidLinked = p.linked == nil || d.revisionStamp == ""
	}
	if b, ok := d.buildInfo(); ok && b != nil {
		p.available = true
		// Local Git tags can set Main.Version; only a version plus module checksum
		// supplies affirmative module-cache provenance without a VCS stamp.
		// Local replacements do not establish module-proxy provenance.
		if b.Main.Replace == nil && releasedModuleVersion(b.Main.Version) && b.Main.Sum != "" {
			p.distribution = true
		}
		seen := make(map[string]string)
		for _, s := range b.Settings {
			if s.Key == "vcs" || s.Key == "vcs.revision" || s.Key == "vcs.modified" {
				p.vcsPresent = true
				if previous, exists := seen[s.Key]; exists && previous != s.Value {
					if s.Key == "vcs.modified" {
						p.modifiedDuplicate = true
					} else {
						p.identityDuplicate = true
					}
				}
				seen[s.Key] = s.Value
			}
			switch s.Key {
			case "vcs":
				p.vcs = s.Value
			case "vcs.revision":
				p.revision = s.Value
			case "vcs.modified":
				p.modified = s.Value == "true"
				p.vcsModified = s.Value
			}
		}
	}
	file := d.sourceLocation()
	if filepath.IsAbs(file) && filepath.Base(filepath.Dir(file)) == "mcp" && filepath.Base(filepath.Dir(filepath.Dir(file))) == "internal" {
		p.sourceRoot = filepath.Dir(filepath.Dir(filepath.Dir(file)))
	}
	return p
}

var releasedModuleVersionPattern = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z]+([.-][0-9A-Za-z]+)*)?(\+[0-9A-Za-z]+([.-][0-9A-Za-z]+)*)?$`)

func releasedModuleVersion(v string) bool {
	// Require a version, not merely a nonempty development label.
	return releasedModuleVersionPattern.MatchString(v)
}

func validGitRevision(v string) bool {
	if len(v) != 40 && len(v) != 64 {
		return false
	}
	for _, r := range v {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// boundedGitOutput prevents unexpected command output from growing without bound.
type boundedGitOutput struct{ text strings.Builder }

func (b *boundedGitOutput) Write(p []byte) (int, error) {
	if b.text.Len()+len(p) > 64*1024 {
		return 0, errors.New("git output exceeds freshness probe limit")
	}
	return b.text.Write(p)
}

func runStalenessGit(ctx context.Context, root string) (string, error) {
	return sourceGit(ctx, "-C", root, "rev-parse", "HEAD", "--show-toplevel")
}

// Only Git reporting a failed chdir can select the alternate probe.
var errCheckoutMissing = errors.Join(errors.New("checkout missing"), os.ErrNotExist)

func sourceGit(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-optional-locks"}, args...)...)
	for _, e := range os.Environ() {
		key, _, _ := strings.Cut(e, "=")
		if strings.HasPrefix(key, "GIT_") {
			continue
		}
		cmd.Env = append(cmd.Env, e)
	}
	// Inherited Git environment cannot redirect repository discovery or object lookup.
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0", "LC_ALL=C", "LANGUAGE=", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=")
	var stdout, stderr boundedGitOutput
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		// Git's C-locale chdir diagnostic distinguishes a missing checkout without
		// a second stat. LANGUAGE is cleared defensively alongside LC_ALL=C.
		// Unrecognised stderr still refuses as source_probe_failed; matching is
		// never load-bearing for safety.
		diagnostic := stderr.text.String()
		if strings.Contains(diagnostic, "cannot change to") && strings.Contains(diagnostic, "No such file or directory") {
			return "", errCheckoutMissing
		}
		if strings.Contains(stderr.text.String(), "not a git repository") {
			return "", errSourceRepository
		}
		return "", err
	}
	return stdout.text.String(), nil
}

var errSourceRepository = errors.New("source is not a git repository")

func (w *staleBinaryWatcher) evaluateProvenance(s stalenessStatus) stalenessStatus {
	p := w.provenance
	fail := func(reason freshness.Reason) stalenessStatus {
		s.freshness = string(freshness.StateUnverifiable)
		s.reason = string(reason)
		return s
	}
	if p.invalidLinked {
		return fail(freshness.ReasonBuildProvenanceInvalid)
	}
	if p.revisionStamp != "" || p.modifiedStamp != "" {
		// Never expose a disputed authority as the resolved build revision.
		s.buildRevision = ""
		s.buildModified = p.modified || p.modifiedStamp == "true"
		if !validGitRevision(p.revisionStamp) || (p.modifiedStamp != "true" && p.modifiedStamp != "false") {
			return fail(freshness.ReasonBuildProvenanceInvalid)
		}
		if p.vcsPresent {
			if p.identityDuplicate || p.vcs != "git" || !validGitRevision(p.revision) {
				return fail(freshness.ReasonBuildProvenanceInvalid)
			}
			// Contradictory authorities cannot establish which build is running.
			if p.revisionStamp != p.revision {
				return fail(freshness.ReasonBuildProvenanceConflict)
			}
			if p.modifiedDuplicate || (p.vcsModified != "true" && p.vcsModified != "false") {
				return fail(freshness.ReasonBuildProvenanceInvalid)
			}
			if p.vcsModified != p.modifiedStamp {
				return fail(freshness.ReasonBuildProvenanceConflict)
			}
		}
		p.revision = p.revisionStamp
		p.modified = s.buildModified
		s.buildRevision = p.revision
	} else if !p.distribution && (!p.available || p.vcs != "git" || !validGitRevision(p.revision)) {
		return fail(freshness.ReasonBuildProvenanceMissing)
	}
	if p.modified {
		return fail(freshness.ReasonDirtyBuild)
	}
	// Source comparison is inapplicable for affirmatively identified distributions,
	// not an unanswered check treated as success. Replacement was already checked.
	if p.distribution {
		s.freshness = string(freshness.StateCurrent)
		return s
	}
	if p.sourceRoot == "" {
		return fail(freshness.ReasonSourceRootUnknown)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	output, err := w.deps.git(ctx, p.sourceRoot)
	var reason freshness.Reason
	if errors.Is(err, errCheckoutMissing) && p.linked != nil {
		s.commonDir = p.linked.common
		s.sourceRevision, s.sourceRef, reason = p.linked.observe(ctx, p.sourceRoot, p.revision)
	} else {
		s.sourceRevision, reason = checkoutRevision(output, err, p.sourceRoot)
	}
	if reason != "" {
		return fail(reason)
	}
	buildRevision, sourceRevision := p.revision, s.sourceRevision
	if buildRevision != sourceRevision {
		s.freshness = string(freshness.StateStale)
		s.reason = string(freshness.ReasonSourceRevisionMismatch)
		return s
	}
	s.freshness = string(freshness.StateCurrent)
	return s
}

func checkoutRevision(output string, err error, root string) (string, freshness.Reason) {
	var launchErr *os.PathError
	if errors.As(err, &launchErr) {
		return "", freshness.ReasonSourceProbeFailed
	}
	if errors.Is(err, os.ErrNotExist) {
		return "", freshness.ReasonSourceMissing
	}
	if errors.Is(err, errSourceRepository) {
		return "", freshness.ReasonSourceRepositoryInvalid
	}
	if err != nil {
		return "", freshness.ReasonSourceProbeFailed
	}
	lines := strings.Split(strings.TrimSuffix(output, "\n"), "\n")
	// Defensive only: we do not believe Git emits CRLF here; it has not been measured.
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], "\r")
	}
	if len(lines) != 2 || !validGitRevision(lines[0]) {
		return "", freshness.ReasonSourceProbeFailed
	}
	// Git reports a physical toplevel; compiler paths may traverse symlinks.
	// Compare directory identity and refuse if either identity is unavailable.
	gitRoot, gitRootErr := os.Stat(lines[1])
	sourceRoot, sourceRootErr := os.Stat(root)
	if gitRootErr != nil || sourceRootErr != nil || !os.SameFile(gitRoot, sourceRoot) {
		return "", freshness.ReasonSourceRepositoryInvalid
	}
	return lines[0], ""
}
