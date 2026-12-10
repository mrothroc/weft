package executor

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const effectRedirectOption = "http.followRedirects=false"

func (e effectCredentialEntry) scopedRedirect() bool {
	return e.key != "http.followredirects" && strings.HasPrefix(e.key, "http.") && strings.HasSuffix(e.key, ".followredirects")
}

var effectOrdinaryHelper = regexp.MustCompile(`^(?:[A-Za-z0-9][A-Za-z0-9._-]*|/[A-Za-z0-9._/-]+)(?:[ \t]+(?:~/[A-Za-z0-9._/-]+|(?:[A-Za-z0-9._/:@%+=,-]+|'[^'\x00-\x1f\x7f]*'|"[^"$\\\x60\x00-\x1f\x7f]*")+))*$`)

func effectShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func (e effectCredentialEntry) shimEligible() bool {
	return effectOrdinaryHelper.MatchString(e.value)
}

func (v *effectCredentialView) hasAppleLayer() bool {
	return len(v.entries) != 0 && v.entries[0].scope == effectAppleSystemScope
}

func (v *effectCredentialView) alternateContext() bool {
	for _, item := range v.original {
		name, value, _ := strings.Cut(item, "=")
		switch strings.ToLower(name) {
		case "https_proxy", "http_proxy", "all_proxy":
			if value != "" {
				return true
			}
		}
	}
	for _, entry := range v.entries {
		if entry.scopedRedirect() {
			return true
		}
		key := entry.key
		last := key[strings.LastIndexByte(key, '.')+1:]
		if strings.HasPrefix(key, "http.") {
			switch last {
			case "proxy", "sslcert", "sslkey", "sslcertpasswordprotected", "proxysslcert", "proxysslkey", "proxysslcertpasswordprotected":
				return true
			}
		}
		if strings.HasPrefix(key, "remote.") && (last == "vcs" || last == "proxy") {
			return true
		}
	}
	return false
}

func effectURLHasPassword(value string) bool {
	u, err := url.Parse(value)
	if err != nil {
		return false
	}
	_, present := u.User.Password()
	return present
}

func effectFrame(tag, id string) string {
	return "!f() { printf '%s:%s\\n' " + effectShellQuote(tag+":"+id) + " \"$1\" >&2; }; f"
}

func (s *effectSnapshot) effectSelectedHelpers(ctx context.Context, env []string, resolved string, entries []effectCredentialEntry, tag string) (map[int]bool, bool) {
	if !strings.HasSuffix(resolved, "/") {
		resolved += "/"
	}
	out, frames, ok := s.privateGit(ctx, env, "url="+resolved+"\n\n", "credential", "reject")
	if !ok || out != "" || !strings.HasSuffix(frames, tag+":end:erase\n") {
		return nil, false
	}
	selected := make(map[int]bool)
	prefix := strings.TrimSuffix(frames, tag+":end:erase\n")
	if prefix == "" {
		return selected, true
	}
	if !strings.HasSuffix(prefix, "\n") {
		return nil, false
	}
	previous := -1
	for frame := range strings.SplitSeq(strings.TrimSuffix(prefix, "\n"), "\n") {
		id, found := strings.CutPrefix(frame, tag+":")
		id, erased := strings.CutSuffix(id, ":erase")
		index, err := strconv.Atoi(id)
		if !found || !erased || err != nil || strconv.Itoa(index) != id || index <= previous || index >= len(entries) || !entries[index].helper() {
			return nil, false
		}
		selected[index] = true
		previous = index
	}
	return selected, true
}

func effectRestoreSelectors(env []string) string {
	var script strings.Builder
	for _, name := range []string{"GIT_CONFIG_GLOBAL", "GIT_CONFIG_SYSTEM", "GIT_CONFIG_NOSYSTEM"} {
		value := ""
		assigned := false
		for _, item := range env {
			if entry, ok := strings.CutPrefix(item, name+"="); ok {
				value, assigned = entry, true
			}
		}
		if assigned {
			script.WriteString("export " + name + "=" + effectShellQuote(value) + "; ")
		} else {
			script.WriteString("unset " + name + "; ")
		}
	}
	return script.String()
}

func effectGuardedEntries(root *os.Root, dir string, view *effectCredentialView, selected map[int]bool, flag string) ([]effectCredentialEntry, error) {
	entries := slices.Clone(view.entries)
	restore := effectRestoreSelectors(view.original)
	fail := ": > " + effectShellQuote(flag) + "; exit 1"
	for index, entry := range entries {
		if !entry.helper() {
			continue
		}
		if !selected[index] {
			entries[index].value = "!f() { " + fail + "; }; f"
			continue
		}
		command := entry.value
		if !strings.HasPrefix(command, "/") {
			command = "git credential-" + command
		}
		var cases strings.Builder
		for _, verb := range []string{"get", "store"} {
			name := strconv.Itoa(index) + "-" + verb
			if err := root.WriteFile(name, []byte(command+" "+verb), 0600); err != nil {
				return nil, err
			}
			cases.WriteString(verb + ") (set --; program=$(/bin/cat " + effectShellQuote(filepath.Join(dir, name)) + ") || { " + fail + "; }; eval \"$program\") ;; ")
		}
		entries[index].value = "!f() { " + restore + "case \"$1\" in " + cases.String() + "erase) exit 0 ;; *) " + fail + " ;; esac; }; f"
	}
	return entries, nil
}

func (s *effectSnapshot) readAdvertisement(ctx context.Context, view *effectCredentialView, destination string) (string, error) {
	args := []string{"-c", effectRedirectOption, "ls-remote", "--refs", "--", destination}
	if effectURLHasPassword(destination) {
		return "", errors.New("destination contains an embedded password")
	}
	unavailable := func() (string, error) {
		subcommand, class, safeArgs := effectCommandTemplate(args)
		return "", &GitObservationError{
			Subcommand: subcommand, ArgvClass: class, Args: safeArgs,
			Status: "policy_unavailable", refFailure: effectRedirectPolicyUnavailable,
			message: "cannot establish the advertisement redirect policy",
		}
	}
	if view == nil || !view.complete {
		return unavailable()
	}
	// Freeze the resolved system/global configuration for both paths. Git
	// ranks scoped keys above the generic flag, even after insteadOf rewrites.
	// Removing all scoped redirect settings from the replay avoids URL matching
	// assumptions and a race with edits to the operator's files or includes.
	entries := slices.DeleteFunc(slices.Clone(view.entries), effectCredentialEntry.scopedRedirect)
	for _, entry := range view.entries {
		if entry.scope == effectAppleSystemScope && entry.scopedRedirect() {
			return unavailable()
		}
	}
	stockDir, err := os.MkdirTemp(s.reader, "advertisement-")
	if err != nil {
		return unavailable()
	}
	defer func() { _ = os.RemoveAll(stockDir) }()
	stockRoot, err := os.OpenRoot(stockDir)
	if err != nil {
		return unavailable()
	}
	defer func() { _ = stockRoot.Close() }()
	stock := effectProfileEnv(view, stockDir)
	if err := writeEffectCredentialConfig(stockRoot, entries); err != nil {
		return unavailable()
	}
	if !s.matchesCredentialProfile(ctx, stock, view.entries, entries) {
		return unavailable()
	}
	run := func(env []string) (string, error) { return effectGit(ctx, s.git, s.reader, env, args...) }
	runStock := func() (string, error) { return run(stock) }
	// --get-url resolves insteadOf locally and opens no transport.
	resolved, diagnostic, ok := s.privateGit(ctx, stock, "", "ls-remote", "--get-url", "--", destination)
	if !ok || diagnostic != "" || !strings.HasSuffix(resolved, "\n") {
		return runStock()
	}
	resolved = strings.TrimSuffix(resolved, "\n")
	if effectURLHasPassword(resolved) {
		return "", errors.New("destination contains an embedded password")
	}
	u, err := url.Parse(resolved)
	if err != nil || !strings.HasPrefix(resolved, "https://") || u.Host == "" || strings.ContainsAny(resolved, "?#") ||
		strings.ContainsFunc(resolved, func(r rune) bool { return r < 32 || r == 127 }) || view.alternateContext() {
		return runStock()
	}
	dir, err := os.MkdirTemp(s.reader, "credential-")
	if err != nil {
		return runStock()
	}
	defer func() { _ = os.RemoveAll(dir) }()
	root, err := os.OpenRoot(dir)
	if err != nil {
		return runStock()
	}
	defer func() { _ = root.Close() }()
	env := effectProfileEnv(view, dir)

	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return runStock()
	}
	tag := hex.EncodeToString(nonce[:])
	markers := slices.Clone(entries)
	for i, entry := range markers {
		if entry.helper() {
			markers[i].value = effectFrame(tag, strconv.Itoa(i))
		}
	}
	markers = append(markers, effectCredentialEntry{scope: "global", key: "credential.helper", value: effectFrame(tag, "end"), hasValue: true})
	if err := writeEffectCredentialConfig(root, markers); err != nil {
		return runStock()
	}
	if view.hasAppleLayer() && !s.matchesCredentialProfile(ctx, env, view.entries, markers) {
		return runStock()
	}
	selected, ok := s.effectSelectedHelpers(ctx, env, resolved, entries, tag)
	if !ok {
		return runStock()
	}
	for index := range selected {
		if !entries[index].shimEligible() {
			return runStock()
		}
	}

	flag := filepath.Join(dir, "unavailable")
	protected := *view
	protected.entries = entries
	guarded, err := effectGuardedEntries(root, dir, &protected, selected, flag)
	if err != nil {
		return runStock()
	}
	if err := writeEffectCredentialConfig(root, guarded); err != nil {
		return runStock()
	}
	if view.hasAppleLayer() && !s.matchesCredentialProfile(ctx, env, view.entries, guarded) {
		return runStock()
	}
	data, err := run(env)
	if _, statErr := root.Stat("unavailable"); !os.IsNotExist(statErr) {
		return "", errors.Join(err, errors.New("credential helper context unavailable"))
	}
	return data, err
}
