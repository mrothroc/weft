package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

type effectCredentialEntry struct {
	scope, key, value, origin string
	hasValue                  bool
}

func (e effectCredentialEntry) helper() bool {
	return strings.HasPrefix(e.key, "credential.") && strings.HasSuffix(e.key, ".helper") && e.value != ""
}

type effectCredentialView struct {
	entries  []effectCredentialEntry
	original []string
	complete bool
}

// The inventory is for the repository-free reader, independent of destination
// discovery in the source repository.
func (s *effectSnapshot) credentialView(ctx context.Context) (*effectCredentialView, error) {
	resolved, err := filepath.EvalSymlinks(s.reader)
	if err != nil || !filepath.IsAbs(resolved) || strings.ContainsRune(filepath.Dir(resolved), os.PathListSeparator) {
		return nil, errors.New("repository-free advertisement reader unavailable")
	}
	env := append(slices.Clone(s.remoteEnv), "GIT_CEILING_DIRECTORIES="+filepath.Dir(resolved))
	rows, ok := s.readCredentialConfig(ctx, env, "")
	return &effectCredentialView{entries: rows, original: env, complete: ok}, nil
}

func (s *effectSnapshot) privateGit(ctx context.Context, env []string, input string, args ...string) (stdout, stderr string, ok bool) {
	cmd, out, errout := effectGitCommand(ctx, s.git, s.reader, env, args...)
	if input != "" {
		cmd.Stdin = strings.NewReader(input)
	}
	err := cmd.Run()
	if err != nil || out.overflow || !errout.Complete() || errout.Truncated() {
		return "", "", false
	}
	return out.String(), errout.String(), true
}

const effectAppleSystemScope = "apple-system"

func (s *effectSnapshot) readCredentialConfig(ctx context.Context, env []string, appleOrigin string) ([]effectCredentialEntry, bool) {
	data, diagnostic, ok := s.privateGit(ctx, env, "", "config", "--null", "--show-scope", "--show-origin", "--includes", "--list")
	if !ok || diagnostic != "" {
		return nil, false
	}
	if appleOrigin == "" && strings.HasPrefix(data, "unknown\x00") && runtime.GOOS == "darwin" {
		version, diagnostic, ok := s.privateGit(ctx, env, "", "--version")
		if !ok || diagnostic != "" || !strings.Contains(version, " (Apple Git-") {
			return nil, false
		}
		execPath, diagnostic, ok := s.privateGit(ctx, env, "", "--exec-path")
		if !ok || diagnostic != "" {
			return nil, false
		}
		appleOrigin = effectAppleConfigOrigin(strings.TrimSuffix(execPath, "\n"))
	}
	return parseEffectCredentialConfig(data, appleOrigin)
}

func effectAppleConfigOrigin(execPath string) string {
	if !filepath.IsAbs(execPath) || filepath.Clean(execPath) != execPath || strings.ContainsAny(execPath, "\r\n") {
		return ""
	}
	library := filepath.Dir(execPath)
	if filepath.Base(execPath) != "git-core" || (filepath.Base(library) != "libexec" && filepath.Base(library) != "lib") {
		return ""
	}
	usr := filepath.Dir(library)
	developer := filepath.Dir(usr)
	if filepath.Base(usr) != "usr" || (filepath.Base(developer) != "CommandLineTools" &&
		(filepath.Base(developer) != "Developer" || filepath.Base(filepath.Dir(developer)) != "Contents")) {
		return ""
	}
	return "file:" + filepath.Join(usr, "share", "git-core", "gitconfig")
}

func parseEffectCredentialConfig(data, appleOrigin string) ([]effectCredentialEntry, bool) {
	var rows []effectCredentialEntry
	previousScope := ""
	for data != "" {
		scope, rest, found := strings.Cut(data, "\x00")
		origin, rest, hasOrigin := strings.Cut(rest, "\x00")
		entry, rest, hasEntry := strings.Cut(rest, "\x00")
		if !found || !hasOrigin || !hasEntry {
			return nil, false
		}
		data = rest
		key, value, hasValue := strings.Cut(entry, "\n")
		switch scope {
		case "unknown":
			if appleOrigin == "" || origin != appleOrigin || (previousScope != "" && previousScope != effectAppleSystemScope) ||
				(strings.HasPrefix(key, "credential.") && (key != "credential.helper" || !hasValue)) {
				return nil, false
			}
			scope = effectAppleSystemScope
		case "system", "global":
			origin = ""
		default:
			return nil, false
		}
		previousScope = scope
		if key == "include.path" || (strings.HasPrefix(key, "includeif.") && strings.HasSuffix(key, ".path")) {
			if scope == effectAppleSystemScope {
				return nil, false
			}
			continue
		}
		rows = append(rows, effectCredentialEntry{scope: scope, key: key, value: value, origin: origin, hasValue: hasValue})
	}
	return rows, true
}

// The built-in layer stays in place. The first system-file entry clears its
// inherited helpers, which are then replayed in their original order before
// any operator system entries. Other built-in settings keep their native scope.
func effectProfileEntries(entries []effectCredentialEntry) []effectCredentialEntry {
	if len(entries) == 0 || entries[0].scope != effectAppleSystemScope {
		return entries
	}
	rows := []effectCredentialEntry{{scope: "system", key: "credential.helper", hasValue: true}}
	for _, entry := range entries {
		if entry.scope == effectAppleSystemScope {
			if entry.key != "credential.helper" {
				continue
			}
			entry.scope, entry.origin = "system", ""
		}
		rows = append(rows, entry)
	}
	return rows
}

func (s *effectSnapshot) matchesCredentialProfile(ctx context.Context, env []string, original, replay []effectCredentialEntry) bool {
	origin := ""
	var expected []effectCredentialEntry
	if len(original) != 0 && original[0].scope == effectAppleSystemScope {
		origin = original[0].origin
		for _, row := range original {
			if row.scope != effectAppleSystemScope {
				break
			}
			expected = append(expected, row)
		}
	}
	expected = append(expected, effectProfileEntries(replay)...)
	actual, ok := s.readCredentialConfig(ctx, env, origin)
	return ok && slices.Equal(actual, expected)
}

var effectConfigSubsectionQuote = strings.NewReplacer(`\`, `\\`, `"`, `\"`)
var effectConfigValueQuote = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`, "\b", `\b`)

func writeEffectCredentialConfig(root *os.Root, entries []effectCredentialEntry) error {
	var system, global strings.Builder
	for _, e := range effectProfileEntries(entries) {
		buffer := &global
		if e.scope == "system" {
			buffer = &system
		}
		section, rest, _ := strings.Cut(e.key, ".")
		buffer.WriteString("[" + section)
		if dot := strings.LastIndexByte(rest, '.'); dot >= 0 {
			buffer.WriteString(` "` + effectConfigSubsectionQuote.Replace(rest[:dot]) + `"`)
			rest = rest[dot+1:]
		}
		buffer.WriteString("]\n" + rest)
		if e.hasValue {
			buffer.WriteString(` = "` + effectConfigValueQuote.Replace(e.value) + `"`)
		}
		buffer.WriteByte('\n')
	}
	if err := root.WriteFile("system", []byte(system.String()), 0600); err != nil {
		return err
	}
	return root.WriteFile("global", []byte(global.String()), 0600)
}

func effectProfileEnv(view *effectCredentialView, dir string) []string {
	return append(slices.Clone(view.original),
		"GIT_CONFIG_GLOBAL="+filepath.Join(dir, "global"),
		"GIT_CONFIG_SYSTEM="+filepath.Join(dir, "system"))
}
