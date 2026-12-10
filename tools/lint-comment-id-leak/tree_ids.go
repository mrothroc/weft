package main

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// The whole-tree ID rule. The digit rule above covers Go comments and a few
// scoped provenance files at 15+ digits; this rule covers EVERY tracked text
// file, because the publication leak is a work-item ID anywhere in the public
// tree (docs, fixtures, JSON, SQL, hooks), not only in comments.
//
// Entity IDs are random int64 values, so their width varies. Classifying every
// digit run in the tree against the project store found real IDs at 19, 18 and
// 17 digits and none at 16, hence minTreeIDDigits. The allow token does NOT
// apply here: the only escape is an exact (path, value) entry in treeIDExempt,
// so a new real ID added to an exempted file still fails.
const minTreeIDDigits = 17

// treeIDExtraFilesEnv appends extra files (newline/space/comma-separated,
// absolute or root-relative) to the whole-tree scan, without exemptions. The
// Makefile selftest uses it to inject an offender at a temp path.
const treeIDExtraFilesEnv = "LINT_COMMENT_ID_LEAK_EXTRA_FILES"

// binarySniffLen matches git's own heuristic (`git grep -I`): a NUL byte in the
// first 8000 bytes marks a file as binary.
const binarySniffLen = 8000

// treeIDExemptionsFile holds treeIDExempt, whose entries must spell the exempt
// values, so the rule does not scan it. Every entry there carries a reason
// (TestTreeIDExemptionsAreReasoned), and the file is reviewed like any code.
const treeIDExemptionsFile = "tools/lint-comment-id-leak/id_exemptions.go"

type treeIDViolation struct {
	File  string
	Line  int
	Value string
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

func isHexLetter(b byte) bool { return (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F') }

// longDigitRuns returns every maximal run of at least minTreeIDDigits digits
// on one line that can be an ID. Maximal runs never consume a neighbouring
// character, so two IDs one separator apart are both returned. A run is
// skipped when its maximal [0-9A-Fa-f] token holds a hex letter (a git SHA or
// a sha256 digest, which regenerated files change every commit) or when it is
// the fraction of a decimal number ("<digit>.<run>").
func longDigitRuns(line string) []string {
	var out []string
	for i := 0; i < len(line); {
		if !isDigit(line[i]) {
			i++
			continue
		}
		start := i
		for i < len(line) && isDigit(line[i]) {
			i++
		}
		end := i
		if end-start < minTreeIDDigits {
			continue
		}
		if start >= 2 && line[start-1] == '.' && isDigit(line[start-2]) {
			continue
		}
		if hexTokenHasLetter(line, start, end) {
			continue
		}
		out = append(out, line[start:end])
	}
	return out
}

// hexTokenHasLetter reports whether the maximal hex-character token around
// line[start:end] contains a hex letter.
func hexTokenHasLetter(line string, start, end int) bool {
	for j := start - 1; j >= 0 && (isDigit(line[j]) || isHexLetter(line[j])); j-- {
		if isHexLetter(line[j]) {
			return true
		}
	}
	for j := end; j < len(line) && (isDigit(line[j]) || isHexLetter(line[j])); j++ {
		if isHexLetter(line[j]) {
			return true
		}
	}
	return false
}

// scanTreeIDFile scans one file. text reports whether it was a text file; a
// binary file is skipped and does not count as scanned. exempt holds the exact
// values allowed in this file (nil for none).
func scanTreeIDFile(path, rel string, exempt map[string]string) (out []treeIDViolation, text bool, err error) {
	data, err := os.ReadFile(path) //nolint:gosec // path comes from git ls-files or the selftest env
	if err != nil {
		return nil, false, err
	}
	if bytes.IndexByte(data[:min(len(data), binarySniffLen)], 0) >= 0 {
		return nil, false, nil
	}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for lineNo := 1; scanner.Scan(); lineNo++ {
		for _, v := range longDigitRuns(scanner.Text()) {
			if _, ok := exempt[v]; ok {
				continue
			}
			out = append(out, treeIDViolation{File: rel, Line: lineNo, Value: v})
		}
	}
	return out, true, scanner.Err()
}

func trackedFiles(root string) ([]string, error) {
	out, err := exec.Command("git", "-C", root, "ls-files", "-z").Output() //nolint:gosec // fixed argv
	if err != nil {
		return nil, fmt.Errorf("git ls-files: %w", err)
	}
	var files []string
	for _, p := range bytes.Split(out, []byte{0}) {
		if len(p) > 0 {
			files = append(files, string(p))
		}
	}
	return files, nil
}

func treeIDExtraFiles() []string {
	return strings.FieldsFunc(os.Getenv(treeIDExtraFilesEnv), func(r rune) bool {
		return r == '\n' || r == ' ' || r == '\t' || r == ','
	})
}

// scanTrackedIDs runs the whole-tree rule over root. scanned counts the text
// files read, so a vacuous run (zero) can fail loudly.
func scanTrackedIDs(root string) (vs []treeIDViolation, scanned int, err error) {
	tracked, err := trackedFiles(root)
	if err != nil {
		return nil, 0, err
	}
	for _, rel := range tracked {
		if rel == treeIDExemptionsFile {
			continue
		}
		found, text, err := scanTreeIDFile(filepath.Join(root, rel), rel, treeIDExempt[rel])
		if err != nil {
			if os.IsNotExist(err) {
				// Tracked but deleted in the working tree: nothing to publish.
				continue
			}
			return nil, 0, err
		}
		if text {
			scanned++
		}
		vs = append(vs, found...)
	}
	for _, rel := range treeIDExtraFiles() {
		p := rel
		if !filepath.IsAbs(p) {
			p = filepath.Join(root, rel)
		}
		found, _, err := scanTreeIDFile(p, rel, nil)
		if err != nil {
			return nil, 0, err
		}
		scanned++
		vs = append(vs, found...)
	}
	return vs, scanned, nil
}
