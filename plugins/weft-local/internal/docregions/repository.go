package docregions

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"wefthq.dev/weft/core/execproc"
)

const (
	gitTimeout      = 15 * time.Second
	gitCaptureLimit = 8 << 20
)

type repositorySnapshot struct {
	registry registry
	docs     map[string]*document
	regions  map[string][]region
	findings []Finding
}

func scanRepository(ctx context.Context, root string, reg registry, includeUntracked bool) repositorySnapshot {
	snapshot := repositorySnapshot{
		registry: reg,
		docs:     map[string]*document{},
		regions:  map[string][]region{},
	}
	paths, finding := discoverMarkdown(ctx, root, includeUntracked)
	if finding != nil {
		snapshot.findings = append(snapshot.findings, *finding)
		return snapshot
	}
	rootResolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		snapshot.findings = append(snapshot.findings, operationalFinding(
			"repository_unreadable", "", "", fmt.Sprintf("Cannot resolve repository root: %v", err),
			"Ensure the repository root exists and is readable.",
		))
		return snapshot
	}
	rootResolved, err = filepath.Abs(rootResolved)
	if err != nil {
		snapshot.findings = append(snapshot.findings, operationalFinding(
			"repository_unreadable", "", "", fmt.Sprintf("Cannot make repository root absolute: %v", err),
			"Ensure the repository root is valid.",
		))
		return snapshot
	}

	mirrors := bundledDocMirrors(reg)
	for _, path := range paths {
		if mirrors[path] {
			continue
		}
		doc, finding := readDocument(rootResolved, path)
		if finding != nil {
			snapshot.findings = append(snapshot.findings, *finding)
			continue
		}
		doc.Regions, snapshot.findings = appendParsedRegions(doc, snapshot.findings)
		snapshot.docs[path] = doc
		for _, parsed := range doc.Regions {
			snapshot.regions[parsed.ID] = append(snapshot.regions[parsed.ID], parsed)
		}
	}

	ids := make([]string, 0, len(snapshot.regions))
	for id := range snapshot.regions {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		regions := snapshot.regions[id]
		if len(regions) <= 1 {
			continue
		}
		files := make([]string, 0, len(regions))
		for _, parsed := range regions {
			files = append(files, parsed.File)
		}
		sort.Strings(files)
		snapshot.findings = append(snapshot.findings, policyFinding(
			"duplicate_id", "HIGH", strings.Join(files, ","), id,
			fmt.Sprintf("Generated-region id %q appears %d times in the repository.", id, len(regions)),
			"Give every generated region a repository-unique id.",
		))
	}
	return snapshot
}

// Bundled docs repeat the canonical Markdown byte for byte. Only the registered
// source participates in region discovery. Bundle verification compares the
// staged projection with its source.
func bundledDocMirrors(reg registry) map[string]bool {
	mirrors := make(map[string]bool)
	for _, generator := range reg.Generators {
		dir, name := path.Split(generator.Target)
		if dir == "sdlc-contract/docs/" || dir == "plugins/weft-local/docs/" {
			mirrors["internal/plugin/bundled/staged/weft-local/docs/"+name] = true
		}
	}
	return mirrors
}

func appendParsedRegions(doc *document, findings []Finding) ([]region, []Finding) {
	regions, parsedFindings := parseRegions(doc.Path, doc.Data)
	return regions, append(findings, parsedFindings...)
}

func discoverMarkdown(ctx context.Context, root string, includeUntracked bool) ([]string, *Finding) {
	args := []string{"ls-files", "-z", "--cached"}
	if includeUntracked {
		args = append(args, "--others", "--exclude-standard")
	}
	args = append(args, "--", "*.md")
	result := execproc.Run(ctx, execproc.Spec{
		Binary:          "git",
		Args:            args,
		Dir:             root,
		Timeout:         gitTimeout,
		WaitDelay:       execproc.CLIWaitDelay,
		Env:             stableEnvironment(root),
		ReplaceEnv:      true,
		MaxCaptureBytes: gitCaptureLimit,
	})
	if result.StdoutTruncated || result.StderrTruncated {
		finding := operationalFinding(
			"git_output_too_large", "", "", "Markdown discovery output exceeded the capture limit.",
			"Reduce the repository path set or raise the implementation limit.",
		)
		return nil, &finding
	}
	if result.Class != execproc.Success {
		finding := operationalFinding(
			"git_discovery_failed", "", "",
			fmt.Sprintf("Cannot discover repository Markdown with git: %s", describeProcessFailure(result)),
			"Run the command inside a Git repository and fix the reported Git error.",
		)
		return nil, &finding
	}
	if !utf8.ValidString(result.Stdout) {
		finding := operationalFinding(
			"invalid_git_path", "", "", "Git returned a Markdown path that is not valid UTF-8.",
			"Rename the path to valid UTF-8.",
		)
		return nil, &finding
	}

	seen := map[string]bool{}
	for _, raw := range bytes.Split([]byte(result.Stdout), []byte{0}) {
		if len(raw) == 0 {
			continue
		}
		path := filepath.ToSlash(filepath.Clean(string(raw)))
		if path == "." || path == ".." || strings.HasPrefix(path, "../") || filepath.IsAbs(path) {
			finding := operationalFinding(
				"invalid_git_path", path, "", "Git returned a path outside the repository.",
				"Repair the Git index before checking generated regions.",
			)
			return nil, &finding
		}
		if strings.EqualFold(filepath.Ext(path), ".md") {
			seen[path] = true
		}
	}
	paths := make([]string, 0, len(seen))
	for path := range seen {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return paths, nil
}

func readDocument(rootResolved, path string) (*document, *Finding) {
	candidate := filepath.Join(rootResolved, filepath.FromSlash(path))
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		finding := operationalFinding(
			"document_unreadable", path, "", fmt.Sprintf("Cannot resolve Markdown path: %v", err),
			"Restore the tracked file or repair its symlink.",
		)
		return nil, &finding
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil || !pathWithin(rootResolved, resolved) {
		finding := operationalFinding(
			"symlink_escape", path, "", "Markdown path resolves outside the repository.",
			"Replace the external symlink with a repository-contained document.",
		)
		return nil, &finding
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		detail := "path is not a regular file"
		if err != nil {
			detail = err.Error()
		}
		finding := operationalFinding(
			"document_unreadable", path, "", fmt.Sprintf("Cannot read Markdown document: %s", detail),
			"Restore the document as a readable regular file.",
		)
		return nil, &finding
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		finding := operationalFinding(
			"document_unreadable", path, "", fmt.Sprintf("Cannot read Markdown document: %v", err),
			"Make the document readable and retry.",
		)
		return nil, &finding
	}
	if !utf8.Valid(data) {
		finding := operationalFinding(
			"invalid_utf8", path, "", "Markdown file is not valid UTF-8.",
			"Convert the file to UTF-8 before checking generated regions.",
		)
		return nil, &finding
	}
	newline, err := newlineConvention(data)
	if err != nil {
		finding := operationalFinding(
			"mixed_newlines", path, "", fmt.Sprintf("Cannot preserve the document newline convention: %v", err),
			"Use consistently LF or CRLF line endings in the target document.",
		)
		return nil, &finding
	}
	return &document{
		Path: path, WritePath: resolved, Data: data, Mode: uint32(info.Mode().Perm()),
		Hash: sha256.Sum256(data), Newline: newline,
	}, nil
}

func pathWithin(root, candidate string) bool {
	rel, err := filepath.Rel(root, candidate)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

func stableEnvironment(root string) []string {
	path := os.Getenv("PATH")
	if path == "" {
		path = "/usr/local/bin:/usr/bin:/bin"
	}
	env := []string{
		"PATH=" + path,
		"LANG=C",
		"LC_ALL=C",
		"TZ=UTC",
		"NO_COLOR=1",
		"GIT_TERMINAL_PROMPT=0",
		"PWD=" + root,
	}
	// Toolchain cache locations are not credentials, and build tools such as
	// `go run` cannot operate when both HOME and GOCACHE are absent. The
	// temporary directories keep a generator's build work inside the caller's
	// isolation instead of falling back to /tmp. Preserve only this bounded set
	// of path variables; arbitrary parent variables still do not reach
	// repository-declared generators.
	for _, name := range []string{"HOME", "GOCACHE", "GOPATH", "GOMODCACHE", "XDG_CACHE_HOME", "TMPDIR", "GOTMPDIR", "WEFT_RUNTIME_DIR", "WEFT_BUNDLED_PLUGIN_CACHE"} {
		if value := os.Getenv(name); value != "" {
			env = append(env, name+"="+value)
		}
	}
	// Preserve the caller's CPU scheduling budget without exposing semantic
	// GOFLAGS or unrelated environment variables to generators.
	if value := os.Getenv("GOMAXPROCS"); value != "" {
		env = append(env, "GOMAXPROCS="+value)
	}
	// Pin Go workspace resolution to the repository being verified. Without an
	// explicit GOWORK the go tool walks upward from the generator's working
	// directory and can adopt an unrelated enclosing go.work, resolving modules
	// outside the repository. Use the repository's own go.work when it declares
	// one, and disable workspace mode otherwise.
	env = append(env, "GOWORK="+repositoryGoWork(root))
	return env
}

// repositoryGoWork returns the explicit GOWORK value confining go tool module
// resolution to root: root's own go.work if it is a regular file, and "off"
// otherwise so an enclosing workspace cannot be discovered by walking upward.
func repositoryGoWork(root string) string {
	absolute, err := filepath.Abs(root)
	if err != nil {
		return "off"
	}
	candidate := filepath.Join(absolute, "go.work")
	if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
		return candidate
	}
	return "off"
}

func describeProcessFailure(result execproc.Result) string {
	detail := strings.TrimSpace(result.Stderr)
	if detail == "" && result.Err != nil {
		detail = result.Err.Error()
	}
	if detail == "" {
		detail = fmt.Sprintf("process class %d, exit %d", result.Class, result.ExitCode)
	}
	return detail
}
