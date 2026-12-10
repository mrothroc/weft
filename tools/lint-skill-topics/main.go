// Command lint-skill-topics fails when a bundled-skill Markdown file references
// a `weft docs topic=X` topic that is not in the live docs registry, so
// skill->topic drift cannot ship silently.
//
// # What is scanned
//
// Every TRACKED (`git ls-files`) *.md file under every bundled skills directory
// matching plugins/*/skills (scanRootsGlob, discovered at run time; a glob that
// matches no directory is refused). git ls-files lists only tracked files, so local
// scratch files are never scanned unless injected through the selftest hook. If
// the scan finds zero eligible files, the tool exits 2 (fail loud) so the guard
// can never silently pass by scanning nothing.
//
// # Reference extraction
//
// Only `topic=` forms preceded by `docs` on the same line count. Topic tokens
// must match [a-z][a-z0-9-]*, so placeholders like `topic=...`,
// `topic=<name>`, and `topic=X` are naturally ignored rather than treated as
// concrete topic references.
//
// # Selftest input
//
// LINT_SKILL_TOPICS_EXTRA_FILES (newline/space/comma-separated) appends extra
// files to the scan WITHOUT requiring them to be tracked, so the Makefile
// selftest can feed an intentionally-bad skill at a unique temp path through
// the real gate path and stay concurrency-safe.
//
// Exit codes: 0 = clean, 1 = one or more violations, 2 = operational/vacuous
// failure. Self-tests: tools/lint-skill-topics/main_test.go (Makefile target
// lint-skill-topics-selftest).
package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"wefthq.dev/weft/internal/mcp/docs"
	_ "wefthq.dev/weft/plugins/weft-local"
)

// scanRootsGlob is where bundled skills live. The scope is DERIVED from the
// tree by globbing this pattern rather than restated as a hand-maintained list,
// so a new plugins/<name>/skills directory is scanned without an edit here.
// discoverScanRoots refuses an empty match: a glob that silently scans nothing
// would report OK while looking at no skills at all.
const scanRootsGlob = "plugins/*/skills"

// discoverScanRoots returns every plugins/<name>/skills directory present under
// root, as repo-relative slash paths, sorted for a stable OK line. It FAILS
// CLOSED on a glob that resolves to no directory.
func discoverScanRoots(root string) ([]string, error) {
	matches, err := filepath.Glob(filepath.Join(root, "plugins", "*", "skills"))
	if err != nil {
		return nil, fmt.Errorf("glob %s under %s: %w", scanRootsGlob, root, err)
	}
	var roots []string
	for _, match := range matches {
		info, statErr := os.Stat(match)
		if statErr != nil || !info.IsDir() {
			continue
		}
		rel, relErr := filepath.Rel(root, match)
		if relErr != nil {
			return nil, fmt.Errorf("relativize %s against %s: %w", match, root, relErr)
		}
		roots = append(roots, filepath.ToSlash(rel))
	}
	if len(roots) == 0 {
		return nil, fmt.Errorf("skill scan scope %s matches no directory under %s; refusing to scan an empty scope", scanRootsGlob, root)
	}
	sort.Strings(roots)
	return roots, nil
}

// Go's regexp engine has no backreferences, so this spells out the requested
// `docs ... topic=("?)([a-z][a-z0-9-]*)\1` shape as explicit quoted/bare
// alternatives. Bare topics must end at a boundary — whitespace, a backtick,
// EOL, or common prose punctuation (.,;:)) — so a real reference tucked into a
// sentence ("call `weft docs topic=release-planning`, then...") is still caught
// rather than silently skipped, which in a drift guard would be a false negative.
var topicRefRE = regexp.MustCompile(`docs[^\n]*?topic=(?:"([a-z][a-z0-9-]*)"|([a-z][a-z0-9-]*)(?:[\s` + "`" + `.,;:)]|$))`)

type violation struct {
	file  string
	line  int
	topic string
}

func trackedMarkdown(root string, roots []string) ([]string, error) {
	args := append([]string{"-C", root, "ls-files", "-z"}, patterns(roots)...)
	out, err := exec.Command("git", args...).Output() //nolint:gosec // args are fixed literals
	if err != nil {
		return nil, fmt.Errorf("git ls-files: %w", err)
	}
	var files []string
	for _, p := range strings.Split(string(out), "\x00") {
		if p != "" {
			files = append(files, p)
		}
	}
	return files, nil
}

// patterns builds git ls-files pathspecs. In a git pathspec `*` matches `/` too,
// so `plugins/weft-sdlc/skills/*.md` recursively lists Markdown below the root.
func patterns(roots []string) []string {
	ps := make([]string, 0, len(roots))
	for _, r := range roots {
		ps = append(ps, r+"/*.md")
	}
	return ps
}

func registeredTopics() map[string]struct{} {
	out := make(map[string]struct{})
	for _, t := range docs.Topics() {
		out[t.Name] = struct{}{}
	}
	return out
}

func extractTopics(line string) []string {
	matches := topicRefRE.FindAllStringSubmatch(line, -1)
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		topic := m[1]
		if topic == "" {
			topic = m[2]
		}
		out = append(out, topic)
	}
	return out
}

func scanFile(root, rel string, registered map[string]struct{}) ([]violation, error) {
	f, err := openSkill(root, rel)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	var out []violation
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		for _, topic := range extractTopics(scanner.Text()) {
			if _, ok := registered[topic]; ok {
				continue
			}
			out = append(out, violation{file: rel, line: lineNo, topic: topic})
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func openSkill(root, rel string) (*os.File, error) {
	p := rel
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, rel)
	}
	return os.Open(p) //nolint:gosec // rel comes from git ls-files / selftest env, not arbitrary input
}

func extraFiles() []string {
	raw := os.Getenv("LINT_SKILL_TOPICS_EXTRA_FILES")
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	return strings.FieldsFunc(raw, func(r rune) bool {
		return r == '\n' || r == ' ' || r == '\t' || r == ','
	})
}

func scanSkillTopics(root string, registered map[string]struct{}) (violations []violation, filesScanned int, roots []string, err error) {
	roots, err = discoverScanRoots(root)
	if err != nil {
		return nil, 0, nil, err
	}
	tracked, err := trackedMarkdown(root, roots)
	if err != nil {
		return nil, 0, nil, err
	}
	for _, rel := range tracked {
		filesScanned++
		vs, scanErr := scanFile(root, rel, registered)
		if scanErr != nil {
			return nil, 0, nil, scanErr
		}
		violations = append(violations, vs...)
	}
	for _, rel := range extraFiles() {
		filesScanned++
		vs, scanErr := scanFile(root, rel, registered)
		if scanErr != nil {
			return nil, 0, nil, scanErr
		}
		violations = append(violations, vs...)
	}
	return violations, filesScanned, roots, nil
}

func main() {
	os.Exit(run("."))
}

func run(root string) int {
	violations, filesScanned, roots, err := scanSkillTopics(root, registeredTopics())
	if err != nil {
		fmt.Fprintln(os.Stderr, "lint-skill-topics:", err)
		return 2
	}

	if filesScanned == 0 {
		fmt.Fprintf(os.Stderr, "lint-skill-topics: scanned ZERO tracked .md files under %v; no skills are being checked.\n", roots)
		return 2
	}

	if len(violations) == 0 {
		fmt.Printf("lint-skill-topics: OK (%d tracked .md files under %v; all referenced docs topics are registered)\n", filesScanned, roots)
		return 0
	}

	sort.Slice(violations, func(i, j int) bool {
		if violations[i].file != violations[j].file {
			return violations[i].file < violations[j].file
		}
		if violations[i].line != violations[j].line {
			return violations[i].line < violations[j].line
		}
		return violations[i].topic < violations[j].topic
	})
	for _, v := range violations {
		fmt.Fprintf(os.Stderr, "%s:%d: skill references unregistered docs topic %q\n", v.file, v.line, v.topic)
	}
	return 1
}
