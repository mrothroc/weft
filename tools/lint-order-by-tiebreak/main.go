// Command lint-order-by-tiebreak rejects timestamp-leading SQL ordering
// clauses that do not include a second key and therefore are not total orders.
//
// Scope caveat: the required tiebreak only disambiguates rows whose leading
// timestamp compares EQUAL. It does not, and cannot, detect the distinct defect
// where the timestamp column itself sorts incorrectly -- for example RFC3339Nano
// values stored as TEXT and compared lexically, where trimming trailing zeros
// from the fractional seconds makes a shorter fraction sort after a longer one
// that extends it ('Z' outranks every digit). The tiebreak never runs for such
// rows because their keys are distinct rather than equal. Correcting that
// ordering is a separate concern (canonical fixed-width timestamp encoding) that
// lives outside this guard: write timestamp columns with core/timefmt.Format
// (always 9 fractional digits, UTC) so lexical byte order equals chronological
// order, and this guard's tiebreak only has to settle genuine ties.
package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// This file is scanned by the guard like any other. Split the SQL keywords
// across literals so the matcher's own source cannot manufacture a clause and
// defeat the non-vacuity check, matching lint-sql-offset's self-scan technique.
var orderByPattern = regexp.MustCompile(`(?i)\bORDER[[:space:]]+` + `BY\b`)

type config struct {
	waiverMarker string
}

var productionConfig = config{
	waiverMarker: "order-by-tiebreak-allow:",
}

type finding struct {
	file string
	line int
	text string
}

type report struct {
	violations     []finding
	invalidWaivers []finding
	filesParsed    int
	clauses        int
}

func skipDir(name string) bool {
	if strings.HasPrefix(name, ".") && name != "." {
		return true
	}
	switch name {
	case "vendor", "testdata":
		return true
	}
	return false
}

func isGeneratedName(name string) bool {
	return strings.HasSuffix(name, ".gen.go") || strings.HasSuffix(name, "_generated.go")
}

func scan(root string, cfg config) (report, error) {
	result := report{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if path != root && skipDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || isGeneratedName(name) {
			return nil
		}

		file, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
		if ast.IsGenerated(file) {
			return nil
		}
		result.filesParsed++
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)

		waivers, invalid := collectWaivers(file, fset, rel, cfg.waiverMarker)
		result.invalidWaivers = append(result.invalidWaivers, invalid...)
		ast.Inspect(file, func(node ast.Node) bool {
			lit, ok := node.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			value, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			for _, match := range orderByPattern.FindAllStringIndex(value, -1) {
				result.clauses++
				clause := extractClause(value, match[1])
				keys := splitSortKeys(clause)
				if len(keys) != 1 || !timestampShaped(keys[0]) {
					continue
				}
				line := literalMatchLine(fset, lit, value, match[0])
				if waivers[line] || waivers[line-1] {
					continue
				}
				result.violations = append(result.violations, finding{
					file: rel,
					line: line,
					text: "ORDER " + "BY " + strings.TrimSpace(clause),
				})
			}
			return true
		})
		return nil
	})
	if err != nil {
		return report{}, err
	}
	sortFindings(result.violations)
	sortFindings(result.invalidWaivers)
	return result, nil
}

// collectWaivers indexes valid per-line exceptions and separately records
// reasonless markers. Invalid markers fail the entire run even when another
// valid marker would suppress the nearby ordering violation.
func collectWaivers(file *ast.File, fset *token.FileSet, rel, marker string) (map[int]bool, []finding) {
	valid := make(map[int]bool)
	var invalid []finding
	for _, group := range file.Comments {
		for _, comment := range group.List {
			startLine := fset.Position(comment.Pos()).Line
			for offset, lineText := range strings.Split(comment.Text, "\n") {
				index := strings.Index(lineText, marker)
				if index < 0 {
					continue
				}
				line := startLine + offset
				reason := strings.TrimSpace(lineText[index+len(marker):])
				reason = strings.TrimSpace(strings.TrimSuffix(reason, "*/"))
				if reason == "" {
					invalid = append(invalid, finding{
						file: rel,
						line: line,
						text: "waiver requires a non-empty reason",
					})
					continue
				}
				valid[line] = true
			}
		}
	}
	return valid, invalid
}

func sortFindings(findings []finding) {
	sort.Slice(findings, func(i, j int) bool {
		if findings[i].file != findings[j].file {
			return findings[i].file < findings[j].file
		}
		if findings[i].line != findings[j].line {
			return findings[i].line < findings[j].line
		}
		return findings[i].text < findings[j].text
	})
}

// extractClause starts immediately after the ordering keywords and stops at
// the next top-level paging keyword, statement terminator, unmatched closing
// parenthesis, or literal end. Parenthesized expressions and quoted text may
// contain commas or those terminators without ending the clause.
func extractClause(value string, start int) string {
	depth := 0
	var quote byte
	for i := start; i < len(value); i++ {
		ch := value[i]
		if quote != 0 {
			if ch == quote {
				if i+1 < len(value) && value[i+1] == quote {
					i++
					continue
				}
				quote = 0
			} else if ch == '\\' && quote != '`' && i+1 < len(value) {
				i++
			}
			continue
		}
		switch ch {
		case '\'', '"', '`':
			quote = ch
		case '(':
			depth++
		case ')':
			if depth == 0 {
				return value[start:i]
			}
			depth--
		case ';':
			if depth == 0 {
				return value[start:i]
			}
		default:
			if depth == 0 && (keywordAt(value, i, "LIMIT") || keywordAt(value, i, "OFFSET")) {
				return value[start:i]
			}
		}
	}
	return value[start:]
}

func keywordAt(value string, start int, keyword string) bool {
	end := start + len(keyword)
	if end > len(value) || !strings.EqualFold(value[start:end], keyword) {
		return false
	}
	if start > 0 && identifierByte(value[start-1]) {
		return false
	}
	return end == len(value) || !identifierByte(value[end])
}

func identifierByte(ch byte) bool {
	return ch == '_' || ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9'
}

// splitSortKeys treats only top-level commas as separators. This accepts
// aggregate expressions such as SUM(cost_usd) as one key.
func splitSortKeys(clause string) []string {
	var keys []string
	start := 0
	depth := 0
	var quote byte
	for i := 0; i < len(clause); i++ {
		ch := clause[i]
		if quote != 0 {
			if ch == quote {
				if i+1 < len(clause) && clause[i+1] == quote {
					i++
					continue
				}
				quote = 0
			} else if ch == '\\' && quote != '`' && i+1 < len(clause) {
				i++
			}
			continue
		}
		switch ch {
		case '\'', '"', '`':
			quote = ch
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				appendKey(&keys, clause[start:i])
				start = i + 1
			}
		}
	}
	appendKey(&keys, clause[start:])
	return keys
}

func appendKey(keys *[]string, key string) {
	if key = strings.TrimSpace(key); key != "" {
		*keys = append(*keys, key)
	}
}

// timestampShaped recognizes snake_case and camelCase final components so the
// guard does not silently miss timestamp-leading identifiers in either style.
// Expressions and format placeholders remain outside the rule because their
// runtime leading key cannot be inferred from a static literal.
func timestampShaped(key string) bool {
	key = strings.TrimSpace(key)
	lower := strings.ToLower(key)
	if strings.Contains(key, "(") || strings.Contains(lower, "%s") {
		return false
	}
	fields := strings.Fields(key)
normalize:
	for len(fields) > 1 {
		last := fields[len(fields)-1]
		switch {
		case len(fields) > 2 &&
			strings.EqualFold(fields[len(fields)-2], "NULLS") &&
			(strings.EqualFold(last, "FIRST") || strings.EqualFold(last, "LAST")):
			fields = fields[:len(fields)-2]
		case strings.EqualFold(last, "ASC") || strings.EqualFold(last, "DESC"):
			fields = fields[:len(fields)-1]
		default:
			break normalize
		}
	}
	key = strings.Join(fields, " ")

	if dot := strings.LastIndex(key, "."); dot >= 0 {
		key = strings.TrimSpace(key[dot+1:])
	}
	key = trimIdentifierQuotes(key)
	if key == "" || strings.ContainsAny(key, " \t\r\n") {
		return false
	}
	switch strings.ToLower(finalComponent(key)) {
	case "at", "seen", "time", "timestamp", "date":
		return true
	default:
		return false
	}
}

// finalComponent extracts the final identifier word from the common snake_case
// and simple camelCase spellings used in this repo. Digit-suffixed (createdAt2)
// and internal-acronym (eventISODate) spellings are intentionally not decomposed:
// no such SQL columns exist here, and an under-match can only miss, never false-positive.
func finalComponent(value string) string {
	if separator := strings.LastIndex(value, "_"); separator >= 0 {
		value = value[separator+1:]
	}
	runes := []rune(value)
	for index := len(runes) - 1; index > 0; index-- {
		if unicode.IsLower(runes[index-1]) && unicode.IsUpper(runes[index]) {
			return string(runes[index:])
		}
	}
	return value
}

// trimIdentifierQuotes trims spaces only outside delimiter pairs. The content
// of the innermost delimited identifier is returned verbatim.
func trimIdentifierQuotes(value string) string {
	for {
		trimmed := strings.TrimSpace(value)
		if len(trimmed) < 2 {
			return value
		}
		first, last := trimmed[0], trimmed[len(trimmed)-1]
		switch {
		case first == last && (first == '\'' || first == '"' || first == '`'):
			value = trimmed[1 : len(trimmed)-1]
		case first == '[' && last == ']':
			value = trimmed[1 : len(trimmed)-1]
		default:
			return value
		}
	}
}

func literalMatchLine(fset *token.FileSet, lit *ast.BasicLit, value string, matchStart int) int {
	line := fset.Position(lit.Pos()).Line
	if strings.HasPrefix(lit.Value, "`") {
		line += strings.Count(value[:matchStart], "\n")
	}
	return line
}

func run(root string, cfg config) int {
	report, err := scan(root, cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "lint-order-by-tiebreak:", err)
		return 2
	}
	if report.filesParsed == 0 || report.clauses == 0 {
		fmt.Fprintf(os.Stderr, "lint-order-by-tiebreak: vacuous scan: parsed %d Go files and found %d ordering clauses; check the repository root and scanner configuration\n", report.filesParsed, report.clauses)
		return 2
	}
	if len(report.invalidWaivers) > 0 {
		fmt.Fprintf(os.Stderr, "lint-order-by-tiebreak: %d invalid waiver(s):\n", len(report.invalidWaivers))
		for _, finding := range report.invalidWaivers {
			fmt.Fprintf(os.Stderr, "  %s:%d  %s\n", finding.file, finding.line, finding.text)
		}
		return 2
	}
	if len(report.violations) > 0 {
		fmt.Fprintf(os.Stderr, "lint-order-by-tiebreak: %d timestamp-leading ordering clause(s) lack a second key:\n", len(report.violations))
		for _, finding := range report.violations {
			fmt.Fprintf(os.Stderr, "  %s:%d  %s\n", finding.file, finding.line, finding.text)
		}
		return 1
	}
	fmt.Printf("lint-order-by-tiebreak: OK (%d Go files; %d ordering clauses)\n", report.filesParsed, report.clauses)
	return 0
}

func main() {
	os.Exit(run(".", productionConfig))
}
