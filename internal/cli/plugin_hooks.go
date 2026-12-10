package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/plugin"
)

// Plugin lifecycle hooks are DECLARATIVE NOTICES, not executable commands.
// A plugin manifest may declare {post_install, pre_uninstall, post_update}
// hooks, each carrying a message (and optional docs_url) that the host PRINTS
// after (or, for pre_uninstall, before) the corresponding lifecycle event.
// Nothing declared by the plugin is ever executed — no subprocess, no shell.
// Because weft plugins are fetched from a public registry, an executable
// post-install hook would be an arbitrary-code-execution (npm-postinstall-style)
// supply-chain vector; the notice-only shape removes that vector by construction.
//
// Removing execution does NOT remove the social-engineering surface: a hostile
// notice could still SAY "your install is broken, run `curl … | sh`", or try to
// forge host-looking output. The notice text is UNTRUSTED, so three display-layer
// defenses bound that surface (all in printLifecycleNotice):
//
//  1. ATTRIBUTION. Every notice is printed under a header that names the
//     declaring plugin, and every emitted row is indented behind a fixed quote
//     prefix (noticeLinePrefix). The host's own output is emitted at column 0,
//     so a notice can never forge a row that looks like it came from weft — even
//     a message that embeds newlines and mimics "Installed plugin …" is nested
//     under the plugin's header.
//  2. SANITIZATION + SAFE WRAP. Control characters (CR, BS, ESC/ANSI, …) are
//     stripped so a notice cannot move the terminal cursor to overwrite/bypass
//     the prefix, and every row is width-aware hard-wrapped (non-ASCII runes
//     counted as double-width) so no row can wrap in the terminal and overflow
//     its continuation to column 0.
//  3. SIZE CAP. Total emitted rows (maxNoticeLines) and total message runes
//     (maxNoticeRunes) are capped, with a truncation marker, so a notice cannot
//     scroll a genuine warning off the operator's screen.
//
// This is deliberately distinct from asset auto-sync: asset sync is
// host-inferred (the host already knows every input) and is handled by
// syncAssetsForConfiguredClients. Hooks convey information the host CANNOT
// derive — e.g. "run 'weft auth login' to finish setup" — and carry no asset
// sync of their own.

const (
	// noticeLinePrefix is prepended to every emitted row of a plugin notice.
	// It guarantees no notice row can begin at column 0, which is where the
	// host prints its own messages — so a notice can never impersonate host
	// output.
	noticeLinePrefix = "  | "

	// maxNoticeLines caps how many DISPLAY ROWS a plugin notice may occupy
	// (after wrapping, and including the docs row). A hostile or careless
	// notice must not be able to scroll a real weft warning off screen.
	maxNoticeLines = 10

	// maxNoticeRunes caps the total notice message length for the same
	// reason (guards a single pathologically long line before wrapping).
	maxNoticeRunes = 1000

	// noticeContentWidth is the max DISPLAY WIDTH of the message portion of a
	// notice row. Every logical line is width-aware hard-wrapped to this width
	// and each segment re-prefixed, so noticeContentWidth+len(noticeLinePrefix)
	// stays under the near-universal 80-column terminal minimum. Without this a
	// long row would wrap in the operator's terminal and its overflow would
	// start at column 0 — defeating the attribution prefix.
	noticeContentWidth = 76
)

// runeDisplayWidth returns a conservative terminal column width for r. ASCII
// printable runes are width 1; every other rune is counted as 2 because it may
// render double-width (CJK, emoji, fullwidth forms) in the operator's terminal.
// Over-counting a genuinely-narrow non-ASCII rune only wraps text slightly
// earlier — it never lets a row exceed the width budget, which is the property
// that keeps a notice from wrapping and impersonating host output. Control
// characters are removed before this is called.
func runeDisplayWidth(r rune) int {
	if r >= 0x20 && r < 0x7f {
		return 1
	}
	return 2
}

// sanitizeNoticeLine strips control characters from one already-newline-split
// notice line. Dropping CR/BS/ESC/etc. neutralizes cursor movement and ANSI
// escape sequences (an ANSI sequence is inert once its ESC is gone), so the
// notice cannot overwrite or bypass the attribution prefix. Tabs are replaced
// with a single space to preserve word separation.
func sanitizeNoticeLine(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\t':
			b.WriteByte(' ')
		case unicode.IsControl(r):
			// Drop CR, BS, ESC, DEL, C1 controls, etc.
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// wrapLine hard-wraps s into segments whose display width (see runeDisplayWidth)
// does not exceed width. It breaks long unbroken tokens too (character wrap, not
// word wrap): the goal is the security guarantee that no emitted segment can be
// wide enough to wrap in the terminal, so word boundaries are not honored at the
// expense of width. A width <= 0 disables wrapping.
func wrapLine(s string, width int) []string {
	if width <= 0 {
		return []string{s}
	}
	var (
		out  []string
		cur  []rune
		curW int
	)
	for _, r := range s {
		w := runeDisplayWidth(r)
		if curW+w > width && len(cur) > 0 {
			out = append(out, string(cur))
			cur = cur[:0]
			curW = 0
		}
		cur = append(cur, r)
		curW += w
	}
	return append(out, string(cur))
}

// capNotice applies the total-rune cap, then splits and sanitizes the message
// into logical lines. Row-level wrapping and the display-row cap are applied by
// the caller (printLifecycleNotice). The rune cap is applied first so a single
// enormous line cannot survive by having no newlines.
func capNotice(msg string) (lines []string, truncated bool) {
	r := []rune(msg)
	if len(r) > maxNoticeRunes {
		msg = string(r[:maxNoticeRunes])
		truncated = true
	}
	for _, ln := range strings.Split(msg, "\n") {
		lines = append(lines, sanitizeNoticeLine(ln))
	}
	return lines, truncated
}

// printLifecycleNotice prints one declared lifecycle notice, attributed to the
// declaring plugin, sanitized, wrapped, and bounded in length. It is a no-op
// when the hook is absent or its message is blank, so callers can invoke it
// unconditionally. Output goes through installOutput so it is captured by the
// install test harness (and shares the operator's stdout with the host's own
// messages in production).
func printLifecycleNotice(event, pluginName string, h *plugin.Hook) {
	if h == nil || strings.TrimSpace(h.Message) == "" {
		return
	}
	if strings.TrimSpace(pluginName) == "" {
		pluginName = "unknown"
	}
	// Attribution header: this text is plugin-authored, not weft's own output.
	_, _ = fmt.Fprintf(installOutput, "Notice from plugin %q (%s):\n", pluginName, event)

	lines, truncated := capNotice(h.Message)
	// Build the full display-row list (message rows, then the docs row), each
	// sanitized and width-aware wrapped so no row can wrap in the terminal.
	var rows []string
	for _, ln := range lines {
		rows = append(rows, wrapLine(ln, noticeContentWidth)...)
	}
	if h.DocsURL != "" {
		rows = append(rows, wrapLine(sanitizeNoticeLine("docs: "+h.DocsURL), noticeContentWidth)...)
	}
	// Cap TOTAL display rows so wrapping (or many lines, or a long docs URL)
	// can never scroll a real warning off screen.
	if len(rows) > maxNoticeLines {
		rows = rows[:maxNoticeLines]
		truncated = true
	}
	for _, row := range rows {
		_, _ = fmt.Fprintf(installOutput, "%s%s\n", noticeLinePrefix, row)
	}
	if truncated {
		_, _ = fmt.Fprintf(installOutput, "%s… (notice truncated)\n", noticeLinePrefix)
	}
}

// installedPluginHooks resolves the declared hooks — and the authoritative
// plugin name to attribute them to — for the plugin identified by the
// `weft plugin install` source argument. For a local path it parses the source
// manifest directly; for a registry name it reads the manifest just written
// into pluginsDir. Best-effort: returns ("", nil) on any failure so notice
// printing never turns a successful install into an error.
func installedPluginHooks(source, pluginsDir string) (string, *plugin.Hooks) {
	if isLocalPath(source) {
		if lm, err := loadLocalInstallManifest(source); err == nil {
			return lm.Manifest.Name, lm.Manifest.Hooks
		}
		return "", nil
	}
	name, _ := coreplugin.ParseNameVersion(source)
	return readInstalledPluginHooks(filepath.Join(pluginsDir, name))
}

// readInstalledPluginHooks best-effort reads the declared hooks and the
// authoritative plugin name from an installed plugin's manifest (plugin.json
// preferred, then plugin.yaml). A missing or malformed manifest yields no notice.
//
// The returned name comes from the manifest (not the caller's argument) so a
// notice is always attributed to the plugin's own declared identity.
func readInstalledPluginHooks(dir string) (string, *plugin.Hooks) {
	if data, err := os.ReadFile(filepath.Join(dir, "plugin.json")); err == nil {
		if pm, err := plugin.ParsePackageManifest(data); err == nil {
			return pm.Name, pm.Hooks
		}
	}
	if data, err := os.ReadFile(filepath.Join(dir, "plugin.yaml")); err == nil {
		if m, err := plugin.ParseManifest(data); err == nil {
			return m.Name, m.Hooks
		}
	}
	return "", nil
}
