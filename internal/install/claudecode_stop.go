package install

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"wefthq.dev/weft/internal/pathutil"
	"wefthq.dev/weft/internal/plugin"
)

type stopHook struct {
	path      string
	previous  IndexEntry
	warning   error
	group     any
	args      []string
	unchanged bool
}

func groupID(group any) string {
	raw, _ := json.Marshal(group)
	return hashContent(raw)
}

func (p *AssetPlan) planStop(root string, server MCPServer, prev map[string]IndexEntry, desired map[string]struct{}) error {
	path, err := safeJoinUnder(root, "hooks", "weft-stop.sh")
	if err != nil {
		return err
	}
	helper, err := safeJoinUnder(root, "hooks", "weft-ask.py")
	if err != nil {
		return err
	}
	desired[helper] = struct{}{}
	desired[path] = struct{}{}
	preserve := func() {
		for _, file := range []string{path, helper} {
			if old, ok := prev[file]; ok {
				p.NewIndex.Entries = append(p.NewIndex.Entries, old)
			}
		}
	}
	if server.Command == "" {
		preserve()
		return nil
	}
	py, err := exec.LookPath("python3")
	if err != nil || !filepath.IsAbs(py) || exec.Command(py, "-I", "-c", "import fcntl, sys; sys.exit(sys.version_info < (3,8))").Run() != nil {
		preserve()
		p.Skipped = append(p.Skipped, AssetSkipped{SourcePlugin: "weft-sdlc", SourceID: "weft-stop", AssetType: "stop_hook", Reason: "Reminders will not work here. Install Python 3.8+ with fcntl and rerun weft install --client claude-code"})
		p.Skipped = append(p.Skipped, AssetSkipped{SourcePlugin: "weft-sdlc", SourceID: "weft-ask", AssetType: "helper", Reason: "Install Python 3.8+ with fcntl and rerun weft install --client claude-code"})
		return nil
	}
	// Keep the helper independently managed even when settings conflict.
	script, err := plugin.ClaudeAskScript()
	if err != nil {
		return err
	}
	ask := IndexEntry{Path: helper, AssetType: "helper", SourcePlugin: "weft-sdlc", SourceID: "weft-ask", ContentHash: hashContent(script)}
	before := len(p.Drift)
	if err := claudeCodePlanWrite(p, prev, ask, script, false); err != nil {
		return err
	}
	if len(p.Drift) != before {
		// Never register a locally supplied script for automatic execution.
		if old, ok := prev[path]; ok {
			p.NewIndex.Entries = append(p.NewIndex.Entries, old)
		}
		return nil
	}
	data, err := plugin.ClaudeStopScript()
	if err != nil {
		return err
	}
	args := []string{path, py, server.Command}
	if len(server.Args) == 3 && server.Args[0] == "--db" {
		args = append(args, server.Args[:2]...)
	}
	group := map[string]any{"hooks": []any{
		map[string]any{"type": "command", "command": "/bin/sh", "args": args, "asyncRewake": true, "timeout": 6},
		map[string]any{"type": "command", "command": py, "args": []string{"-I", helper, "check", "--stop"}, "asyncRewake": true, "timeout": 43200},
	}}
	entry := IndexEntry{Path: path, AssetType: "stop_hook", SourcePlugin: "weft-sdlc", SourceID: "weft-stop", StopGroupHash: groupID(group), ContentHash: hashContent(data)}
	if err := claudeCodePlanWrite(p, prev, entry, data, false); err != nil {
		return err
	}
	if len(p.Drift) == before {
		p.stop = &stopHook{path: path, previous: prev[path], group: group, args: args}
	}
	return nil
}

func (p *AssetPlan) applyStop() error {
	root := filepath.Dir(p.IndexPath)
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	lock, err := pathutil.OpenOrCreateRootFile(dir, ".weft-stop.lock", os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	held, err := plugin.TryExclusiveFileLock(lock)
	if err != nil {
		return err
	}
	if !held {
		return fmt.Errorf("another install is updating %s", root)
	}
	file := filepath.Join(root, "settings.json")
	cfg, err := readJSONConfig(file)
	if err != nil {
		return p.skipStop(err)
	}
	if p.Scope == ScopeProject && !p.stop.referencesScript(cfg) {
		file = filepath.Join(root, "settings.local.json")
		cfg, err = readJSONConfig(file)
		if err != nil {
			return p.skipStop(err)
		}
	}
	if _, ok := cfg.doc["hooks"]; !ok {
		cfg.doc["hooks"] = map[string]any{}
	}
	hooks, ok := cfg.doc["hooks"].(map[string]any)
	if !ok {
		return p.skipStop(fmt.Errorf("invalid hooks in %s", file))
	}
	groups, ok := hooks["Stop"].([]any)
	if _, exists := hooks["Stop"]; exists && !ok {
		return p.skipStop(fmt.Errorf("invalid Stop in %s", file))
	}
	kept := make([]any, 0, len(groups)+1)
	found := false
	for _, g := range groups {
		if groupID(g) == p.stop.previous.StopGroupHash && !found {
			found = true
			continue
		}
		if p.stop.usesScript(g) {
			return p.skipStop(fmt.Errorf("unmanaged or modified Stop hook in %s", file))
		}
		kept = append(kept, g)
	}
	if p.stop.group != nil {
		if found && p.stop.previous.StopGroupHash == groupID(p.stop.group) && len(p.Writes)+len(p.Removals) == 0 {
			p.stop.unchanged = true
			return nil
		}
		kept = append(kept, p.stop.group)
		if err := applyManagedAssetPlan(p); err != nil {
			return err
		}
	}
	if p.stop.group == nil && !found {
		return applyManagedAssetPlan(p)
	}
	hooks["Stop"] = kept
	if err := writeStopSettings(file, cfg); err != nil {
		return err
	}
	if p.stop.group == nil {
		return applyManagedAssetPlan(p)
	}
	return nil
}

func (p *AssetPlan) skipStop(reason error) error {
	h := p.stop
	h.warning = reason
	p.Writes = slices.DeleteFunc(p.Writes, func(w AssetWrite) bool { return w.Path == h.path })
	p.Removals = slices.DeleteFunc(p.Removals, func(r AssetRemoval) bool { return r.Path == h.path })
	p.NewIndex.Entries = slices.DeleteFunc(p.NewIndex.Entries, func(e IndexEntry) bool { return e.Path == h.path })
	if h.previous.Path != "" {
		p.NewIndex.Entries = append(p.NewIndex.Entries, h.previous)
	}
	return applyManagedAssetPlan(p)
}

func writeStopSettings(file string, cfg *jsonConfig) error {
	if _, err := os.Lstat(file); os.IsNotExist(err) {
		return writeJSON(file, cfg)
	}
	target, err := filepath.EvalSymlinks(file)
	if err != nil {
		return err
	}
	info, err := os.Stat(target)
	if err != nil {
		return err
	}
	data, err := renderJSON(cfg)
	if err != nil {
		return err
	}
	return atomicWrite(target, data, info.Mode().Perm())
}

func (h *stopHook) usesScript(group any) bool {
	raw, _ := json.Marshal(group)
	script, _ := json.Marshal(h.path)
	helper, _ := json.Marshal(filepath.Join(filepath.Dir(h.path), "weft-ask.py"))
	return strings.Contains(string(raw), string(script)) || strings.Contains(string(raw), string(helper))
}

func (h *stopHook) referencesScript(cfg *jsonConfig) bool {
	hooks, _ := cfg.doc["hooks"].(map[string]any)
	groups, _ := hooks["Stop"].([]any)
	for _, g := range groups {
		if h.usesScript(g) {
			return true
		}
	}
	return false
}

func (p *AssetPlan) CheckStop(w io.Writer) {
	if p.stop != nil && p.stop.warning != nil {
		_, _ = fmt.Fprintf(w, "Reminders will not work here. %v. Check the settings and rerun weft install --client claude-code.\n", p.stop.warning)
		return
	}
	if p.stop == nil || p.stop.group == nil {
		return
	}
	if p.stop.unchanged {
		_, _ = fmt.Fprintf(w, "%s assets: no changes\n", p.Client)
	}
	args := p.stop.args
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/bin/sh", append([]string{args[0], args[1], "--check", string(p.Scope)}, args[2:]...)...).Output()
	if err != nil || len(out) == 0 {
		_, _ = fmt.Fprintln(w, "Reminders will not work here. Check the workspace and provider, then rerun weft install --client claude-code.")
		return
	}
	_, _ = w.Write(out)
}
