package verification

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// AcceptanceChecks separates executable selectors from free text. Never pass
// the original command string to an executor.
type AcceptanceChecks struct {
	Text               string
	Go                 []GoCheck
	Names, Unsupported []string
	Invalid            string
}

type GoCheck struct {
	Packages []string
	Filter   string
	Names    []string
}

var (
	acTestName      = regexp.MustCompile("^Test[A-Z0-9_][A-Za-z0-9_]*$")
	acSelector      = regexp.MustCompile(`^\.(?:/[a-zA-Z0-9_-]+(?:\.[a-zA-Z0-9_-]+)*)*(?:/\.{3})?$`)
	commandStart    = regexp.MustCompile(`(?:^|[\s(:])(?:go\s+(?:test|build|vet|run|fmt|generate)|make|npm|npx|yarn|pnpm|cargo|curl|pytest|python3?|bash|sh|bun|gradle|mvn|dotnet|git|ruff|test\s+-[efd])(?:\s|$)`)
	commandSuffix   = regexp.MustCompile(`(?i)\s+(?:pass(?:es)?|succeeds?|exits? (?:0|zero)|leaves no diff)\b`)
	safeCommand     = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`)
	explicitCommand = regexp.MustCompile(`(?i)(?:^|\s)(?:run|command:?|\$)\s+`)
)

func appendDistinct(list []string, v string) []string {
	if !slices.Contains(list, v) {
		return append(list, v)
	}
	return list
}

// ParseAcceptanceChecks scans prose independently of the sectioned AC format.
func ParseAcceptanceChecks(text string) AcceptanceChecks {
	var p AcceptanceChecks
	var plain strings.Builder
	for _, line := range strings.Split(text, "\n") {
		start := len(p.Go)
		var names []string
		for i, span := range strings.Split(line, "`") {
			if i%2 == 1 {
				p.scan(span, true, &plain, &names)
			} else {
				for _, part := range strings.Split(span, ";") {
					p.scan(part, false, &plain, &names)
				}
			}
			if p.Invalid != "" {
				return p
			}
		}
		if len(p.Go) == start+1 {
			p.Go[start].Names = names
		} else {
			for _, name := range names {
				p.Names = appendDistinct(p.Names, name)
			}
		}
		if len(p.Names) > 64 {
			p.Invalid = "too many named tests"
			return p
		}
	}
	// Coalesce repeated instructions without widening filters.
	var unique []GoCheck
	count := len(p.Names)
	for _, c := range p.Go {
		count += len(c.Names)
		if c.Filter != "" {
			count++
		}
		if count > 64 {
			p.Invalid = "too many named tests"
			return p
		}
		idx := slices.IndexFunc(unique, func(u GoCheck) bool { return u.Filter == c.Filter && slices.Equal(u.Packages, c.Packages) })
		if idx < 0 {
			unique = append(unique, c)
			continue
		}
		for _, name := range c.Names {
			unique[idx].Names = appendDistinct(unique[idx].Names, name)
		}
	}
	p.Go = unique
	p.Text = plain.String()
	return p
}

func (p *AcceptanceChecks) scan(s string, quoted bool, plain *strings.Builder, names *[]string) {
	if p.Invalid != "" {
		return
	}
	s = strings.TrimSpace(s)
	pos := commandStart.FindStringIndex(s)
	if pos == nil {
		if loc := explicitCommand.FindStringIndex(s); loc != nil && strings.Contains(s[loc[1]:], " ") && strings.ContainsAny(s[loc[1]:], "-/") && !acTestName.MatchString(strings.Fields(s[loc[1]:])[0]) {
			pos = []int{loc[1], len(s)}
		} else if quoted && strings.Contains(s, " ") {
			pos = []int{0, len(s)}
		}
	}
	if pos == nil {
		p.prose(s, plain, names)
		return
	}
	prefix := s[:pos[0]]
	cmd := strings.TrimLeftFunc(s[pos[0]:], func(r rune) bool { return unicode.IsSpace(r) || r == '(' || r == ':' })
	fields := strings.Fields(cmd)
	if len(fields) == 0 {
		return
	}
	goTest := len(fields) >= 2 && fields[0] == "go" && fields[1] == "test"
	if !quoted && (goTest && (len(fields) == 2 || fields[2] == "packages") || len(fields) == 1 && fields[0] != "pytest") {
		p.prose(s, plain, names)
		return
	}
	if goTest && (strings.ContainsAny(prefix, "&|=<>") || strings.ContainsAny(cmd, ";&|<>") || strings.Contains(cmd, "$(")) {
		p.Invalid = "unsupported go test expression"
		return
	}
	var tail string
	if !quoted {
		if end := strings.Index(cmd, ". "); end > 0 && cmd[end-1] != ' ' && cmd[end-1] != '.' {
			tail = cmd[end+2:]
			cmd = cmd[:end+1]
		}
		if end := commandSuffix.FindStringIndex(cmd); end != nil {
			tail = strings.TrimLeft(cmd[end[1]:], "., ") + " " + tail
			cmd = cmd[:end[0]]
		}
		cmd = strings.TrimRight(cmd, ",")
		if strings.HasSuffix(cmd, "....") {
			cmd = strings.TrimSuffix(cmd, ".")
		}
		if !strings.HasSuffix(cmd, "...") && !strings.HasSuffix(cmd, " .") {
			cmd = strings.TrimSuffix(cmd, ".")
		}
		fields = strings.Fields(cmd)
	}
	if goTest {
		req, ok := parseGoCheck(fields[2:])
		if !ok || len(p.Go) >= 16 {
			p.Invalid = "unsupported go test arguments or command limit exceeded"
			return
		}
		p.Go = append(p.Go, req)
	} else {
		if !safeCommand.MatchString(fields[0]) || acTestName.MatchString(fields[0]) {
			p.prose(s, plain, names)
			return
		}
		label := fields[0]
		if len(fields) > 1 && safeCommand.MatchString(fields[1]) && slices.Contains([]string{"make", "go", "npm", "cargo", "yarn", "pnpm", "dotnet", "git", "bun"}, label) {
			label += " " + fields[1]
		}
		if len(label) > 128 || len(p.Unsupported) >= 16 {
			p.Invalid = "command label limit exceeded"
			return
		}
		p.Unsupported = appendDistinct(p.Unsupported, label)
	}
	p.prose(prefix, plain, names)
	if tail != "" {
		p.scan(tail, false, plain, names)
	}
}

func (p *AcceptanceChecks) prose(s string, plain *strings.Builder, names *[]string) {
	plain.WriteString(s)
	plain.WriteByte('\n')
	for _, token := range strings.FieldsFunc(s, func(r rune) bool { return strings.ContainsRune(" \r\t(),:;[]{}'\"", r) }) {
		name := strings.TrimSuffix(token, ".")
		if acTestName.MatchString(name) && name != "TestMain" {
			if len(name) > 256 || len(*names) >= 64 {
				p.Invalid = "named test limit exceeded"
				return
			}
			*names = appendDistinct(*names, name)
		}
	}
}

func parseGoCheck(args []string) (GoCheck, bool) {
	var check GoCheck
	seen := map[string]bool{}
	for len(args) > 0 {
		arg := args[0]
		args = args[1:]
		if len(arg) > 256 {
			return check, false
		}
		if strings.HasPrefix(arg, ".") {
			if arg != "./" {
				arg = strings.TrimSuffix(arg, "/")
			}
			if !acSelector.MatchString(arg) || strings.HasSuffix(arg, ".go") || len(check.Packages) >= 32 {
				return check, false
			}
			check.Packages = appendDistinct(check.Packages, arg)
			continue
		}
		key, v, equal := strings.Cut(arg, "=")
		if seen[key] {
			return check, false
		}
		seen[key] = true
		if arg == "-v" {
			continue
		}
		if !equal {
			if len(args) == 0 {
				return check, false
			}
			v, args = args[0], args[1:]
		}
		switch key {
		case "-count", "-p", "-parallel":
			if v != "1" {
				return check, false
			}
		case "-run":
			if len(v) >= 2 && (v[0] == '\'' || v[0] == '"') && v[len(v)-1] == v[0] {
				v = v[1 : len(v)-1]
			}
			v = strings.TrimSuffix(strings.TrimPrefix(v, "^"), "$")
			if !acTestName.MatchString(v) || v == "TestMain" || len(v) > 256 {
				return check, false
			}
			check.Filter = v
		default:
			return check, false
		}
	}
	if len(check.Packages) == 0 {
		check.Packages = []string{"."}
	}
	return check, true
}
