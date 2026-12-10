//go:build darwin || linux

package adhocorch

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// The two stub engines are written into the fixture's private bin directory and
// resolved through PATH, exactly like the real CLIs. Each records what the host
// actually asked for — argv (engine, model, effort, resume token), the prompt as
// delivered, and the workspace it ran in — because model, effort and session
// continuity are only observable at that process boundary.
//
// The witness ordinal comes from the files present, so a stub is identified by
// its engine and its position rather than by a host log line.
// aoCodexStub is a codex-streamjson-shaped engine. The host's native session
// collector requires thread.started with a stable thread id, an
// item.completed agent message and turn.completed, and it rejects a session id
// that contradicts the one it asked to resume — which is exactly the evidence
// the continuity assertions read.
var aoCodexStub = e2eutil.OrchestrationAuthorEngine

// aoPiStub is the reviewer engine: a different adapter, so "a different engine"
// is visible at the process boundary.
//
// Two obligations come from the host, not from this test's convenience:
//   - the design verdict must copy the reference, revision and structural
//     receipt the runner supplies as review input data;
//   - when the host asks for a native session, the engine must leave a valid
//     private session file where the host asked for it.
var aoPiStub = e2eutil.OrchestrationReviewerEngine

// aoInstallEngines installs both stubs plus a deterministic absence of every
// credential helper, so a credential read fails observably instead of silently
// succeeding on the operator's machine.
func aoInstallEngines(t *testing.T, bin string) {
	t.Helper()
	executortest.WriteFakeEngine(t, filepath.Join(bin, "codex"), executortest.WithReadinessArgv(strings.ReplaceAll(aoCodexStub, "ENGINE", "codex"), "login", "status"))
	aoWrite(t, filepath.Join(bin, "pi"), strings.ReplaceAll(aoPiStub, "ENGINE", "pi"), 0700)
	for _, name := range []string{"osascript", "security", "gh", "aws", "notify-send", "open"} {
		aoWrite(t, filepath.Join(bin, name), "#!/bin/sh\nexit 1\n", 0700)
	}
}

// aoWitness is one recorded engine invocation.
type aoWitness struct {
	Engine  string
	Index   string
	Argv    []string
	Prompt  string
	Cwd     string
	Session string
}

// argValue returns the argument following name, from either an "--flag value"
// pair or a bare token.
func (w aoWitness) argValue(name string, occurrence int) string {
	seen := 0
	for i, arg := range w.Argv {
		if arg != name {
			continue
		}
		seen++
		if seen == occurrence && i+1 < len(w.Argv) {
			return w.Argv[i+1]
		}
	}
	return ""
}

// hasArg reports whether the invocation carries name.
func (w aoWitness) hasArg(name string) bool {
	for _, arg := range w.Argv {
		if arg == name {
			return true
		}
	}
	return false
}

// resumed reports whether this invocation was asked to resume a prior session.
func (w aoWitness) resumed() bool { return w.hasArg("resume") && w.argValue("resume", 1) != "" }

func (w aoWitness) String() string {
	return w.Engine + "-" + w.Index + " argv=" + strings.Join(w.Argv, " ") + " cwd=" + w.Cwd + " session=" + w.Session
}

// witnesses reads every recorded invocation in the order it happened.
func (f aoFixture) witnesses(t *testing.T) []aoWitness {
	t.Helper()
	entries, err := os.ReadDir(f.witness)
	if err != nil {
		t.Fatalf("read witness directory: %v", err)
	}
	type key struct {
		engine string
		index  string
	}
	keys := map[key]bool{}
	for _, entry := range entries {
		name := entry.Name()
		index := strings.LastIndex(name, ".")
		if index < 0 {
			continue
		}
		base, suffix := name[:index], name[index+1:]
		if suffix != "argv" && suffix != "meta" && suffix != "prompt" {
			continue
		}
		engine, ordinal, ok := strings.Cut(base, "-")
		if !ok || ordinal == "" {
			continue
		}
		keys[key{engine, ordinal}] = true
	}
	out := make([]aoWitness, 0, len(keys))
	for k := range keys {
		w := aoWitness{Engine: k.engine, Index: k.index}
		w.Argv = append(w.Argv, strings.Split(aoReadFile(t, filepath.Join(f.witness, k.engine+"-"+k.index+".argv")), "\n")...)
		for len(w.Argv) > 0 && w.Argv[len(w.Argv)-1] == "" {
			w.Argv = w.Argv[:len(w.Argv)-1]
		}
		w.Prompt = aoReadFile(t, filepath.Join(f.witness, k.engine+"-"+k.index+".prompt"))
		for _, line := range strings.Split(aoReadFile(t, filepath.Join(f.witness, k.engine+"-"+k.index+".meta")), "\n") {
			name, value, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			switch name {
			case "cwd":
				w.Cwd = value
			case "session":
				w.Session = value
			case "engine":
				w.Engine = value
			}
		}
		out = append(out, w)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Engine != out[j].Engine {
			return out[i].Engine < out[j].Engine
		}
		return out[i].Index < out[j].Index
	})
	return out
}

func aoReadFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path) // #nosec G304 -- fixture-owned witness file.
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}
