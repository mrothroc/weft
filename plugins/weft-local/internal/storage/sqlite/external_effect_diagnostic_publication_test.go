//go:build unix

package sqlite

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/gitcompat"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/testutil/gitfixture"
	"wefthq.dev/weft/internal/redaction"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func init() {
	if role := os.Getenv("EFFECT_PUBLICATION_HELPER"); role != "" {
		os.Exit(diagnosticInheritedProcess(role))
	}
}

func diagnosticInheritedProcess(role string) int {
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Net: "unix", Name: filepath.Clean(os.Getenv("EFFECT_PUBLICATION_SOCKET"))})
	if err != nil {
		return 91
	}
	defer func() { _ = conn.Close() }() // Best-effort fixture cleanup after protocol completion.
	if role == "parent" {
		binary, err := os.Executable()
		if err != nil {
			return 92
		}
		cmd := exec.Command(binary)
		cmd.Env = append(os.Environ(), "EFFECT_PUBLICATION_HELPER=holder")
		cmd.Stderr = os.Stderr
		cmd.Stdout = io.Discard
		if err := cmd.Start(); err != nil {
			return 92
		}
		fmt.Fprintln(os.Stderr, "unregistered-causal-prefix")
	}
	if _, err := fmt.Fprintln(conn, role); err != nil {
		return 93
	}
	reader := bufio.NewReader(conn)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return 93
		}
		switch strings.TrimSpace(line) {
		case "echo":
			if _, err := fmt.Fprintln(conn, "held"); err != nil {
				return 93
			}
		case "exit":
			_ = os.Stderr.Close()
			if _, err := fmt.Fprintln(conn, "exiting"); err != nil {
				return 93
			}
			return 23
		}
	}
}

type diagnosticPipePeers struct {
	parent, holder             net.Conn
	parentReader, holderReader *bufio.Reader
	listener                   *net.UnixListener
}

func diagnosticInheritedListener(t *testing.T) *diagnosticPipePeers {
	t.Helper()
	dir, err := os.MkdirTemp("", "publication-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(dir, "s"), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	_ = listener.SetDeadline(time.Now().Add(12 * time.Second))
	t.Setenv("EFFECT_PUBLICATION_SOCKET", listener.Addr().String())
	peers := &diagnosticPipePeers{listener: listener}
	t.Cleanup(func() {
		for _, conn := range []net.Conn{peers.parent, peers.holder} {
			if conn != nil {
				_, _ = fmt.Fprintln(conn, "exit")
				_ = conn.Close()
			}
		}
		_ = listener.Close()
	})
	return peers
}

func (p *diagnosticPipePeers) ready(t *testing.T) {
	t.Helper()
	for range 2 {
		conn, err := p.listener.Accept()
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.SetDeadline(time.Now().Add(12 * time.Second))
		reader := bufio.NewReader(conn)
		role, err := reader.ReadString('\n')
		if err != nil {
			_ = conn.Close()
			t.Fatal(err)
		}
		switch role {
		case "parent\n":
			p.parent, p.parentReader = conn, reader
		case "holder\n":
			p.holder, p.holderReader = conn, reader
		default:
			t.Fatalf("inherited fixture receipt: %q", role)
		}
	}
	if _, err := fmt.Fprintln(p.holder, "echo"); err != nil {
		t.Fatal(err)
	}
	if line, err := p.holderReader.ReadString('\n'); err != nil || line != "held\n" {
		t.Fatalf("held stderr receipt: %q %v", line, err)
	}
}

type diagnosticCacheWaitContext struct {
	context.Context
	joined chan struct{}
}

func (c diagnosticCacheWaitContext) Done() <-chan struct{} {
	select {
	case c.joined <- struct{}{}:
	default:
	}
	return c.Context.Done()
}

func diagnosticQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func isolatedDiagnosticPublication(t *testing.T) bool {
	t.Helper()
	if os.Getenv("EFFECT_PUBLICATION_ISOLATED") == "1" {
		return true
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), binary, "-test.run=^"+t.Name()+"$", "-test.v")
	cmd.Env = append(os.Environ(), "EFFECT_PUBLICATION_ISOLATED=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("isolated publication proof: %v\n%s", err, out)
	} else {
		t.Log(string(out))
	}
	return false
}

func diagnosticProductionPolicies(ctx context.Context, roots []string) context.Context {
	return executor.WithDiagnosticSanitizers(ctx, executor.DiagnosticSanitizers{
		Publication: func(original string) string { return redaction.SanitizeDiagnosticForPublication(original, roots) },
		SharedProbe: redaction.SanitizeDiagnosticForCache,
	})
}

func diagnosticPublicationWorkspace(t *testing.T) (*executor.Workspace, executor.TaskLease, string) {
	t.Helper()
	for _, key := range redaction.EnvKeys() {
		t.Setenv(key, "")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	gitfixture.Init(t, repo, gitfixture.InitOptions{Files: map[string]string{"tracked": "content"}})
	ref := executor.LeaseRef{Token: "diagnostic-token", Generation: "diagnostic-generation"}
	p, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: filepath.Join(t.TempDir(), "managed"), SourceRoot: repo, Lease: &executor.ManagedWorktreeLease{Ref: ref, HeartbeatInterval: time.Second, ServerTime: time.Now().UTC()}})
	if err != nil {
		t.Fatal(err)
	}
	ws, err := p.Provision(t.Context(), executor.ProvisionOpts{RunID: "diagnostic-run", TaskID: "diagnostic-task", RepoURL: repo, Lease: ref})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Cleanup(context.Background(), ws); err != nil {
			t.Error(err)
		}
	})
	lease := executor.TaskLease{TaskID: ws.TaskID, Run: executor.RunBinding{RunID: ws.RunID, Attempt: 1, Lease: ref}, LeaseToken: ref.Token, LeaseGeneration: ref.Generation}
	return ws, lease, realGit
}

func installDiagnosticGit(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	binary := filepath.Join(dir, "git")
	files, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = files.Close() }() // Root close is cleanup; the fixture write is checked below.
	if err := files.WriteFile("git", []byte("#!/bin/sh\n"+body), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return binary
}

type diagnosticForbiddenEngine struct{ calls int }

func (e *diagnosticForbiddenEngine) Execute(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
	e.calls++
	return gate.StageOutput{}, errors.New("baseline entered engine")
}

func diagnosticObservedFailure(t *testing.T, ctx context.Context, ws *executor.Workspace, lease executor.TaskLease) (*executor.GitObservationError, string, error) {
	t.Helper()
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	defer slog.SetDefault(previous)
	engine := &diagnosticForbiddenEngine{}
	_, err := executor.ExecuteObserved(ctx, ctx, engine, lease, ws, executor.ExternalEffectInvocation{Required: true})
	var unavailable *executor.ExternalEffectCheckError
	var command *executor.GitObservationError
	if !errors.As(err, &unavailable) || !errors.As(err, &command) || unavailable.Evidence.Reason != "baseline_unreadable" || engine.calls != 0 {
		t.Fatalf("baseline did not fail closed with command facts: calls=%d err=%v", engine.calls, err)
	}
	legacy := &executor.ExternalEffectCheckError{Evidence: unavailable.Evidence}
	if err.Error() != legacy.Error() {
		t.Fatalf("diagnostic changed legacy unavailable message: %q != %q", err.Error(), legacy.Error())
	}
	return command, logs.String(), err
}

type diagnosticTerminalRecorder struct {
	executor.TaskSource
	event executor.EscalationEvent
	calls int
}

func (r *diagnosticTerminalRecorder) Escalate(_ context.Context, _ string, event executor.EscalationEvent) error {
	r.calls++
	r.event = event
	return nil
}

func diagnosticFrozenEvent(t *testing.T, f *decisionSelectionFixture, cause error) executor.EscalationEvent {
	t.Helper()
	recorder := &diagnosticTerminalRecorder{}
	lease := executor.TaskLease{TaskID: f.grant.TaskID, Run: f.grant.Run, LeaseToken: f.grant.LeaseToken, LeaseGeneration: f.grant.LeaseGeneration, ExecutionID: f.p.Authority.Worker.ExecutionID}
	finalizer := executor.NewRunFinalizer(f.ctx, executor.RunFinalizerConfig{Lease: lease, Source: recorder})
	handled, err := executor.FinalizeExternalEffect(f.ctx, finalizer, lease, nil, cause)
	if !handled || !errors.Is(err, cause) || recorder.calls != 1 {
		t.Fatalf("terminal cause/owner changed: handled=%t calls=%d err=%v", handled, recorder.calls, err)
	}
	event := recorder.event
	if event.Question == "" || len(event.Question) > 512 || !utf8.ValidString(event.Question) {
		t.Fatalf("invalid frozen question: %q", event.Question)
	}
	raw, err := json.Marshal(daemonproto.TaskCreateEscalationParams{TaskID: event.TaskID, Question: event.Question, Options: event.Options, Metadata: event.Metadata})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := daemonproto.DecodeTaskCreateEscalationParams(raw); err != nil {
		t.Fatalf("real lifecycle decoder rejected frozen question: %v", err)
	}
	return event
}

func diagnosticPublishFrozen(t *testing.T, f *decisionSelectionFixture, event executor.EscalationEvent) daemonproto.OutsideDecisionView {
	t.Helper()
	payload, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	source := daemonproto.OutsideDecisionSourceFromWorker(f.p.Authority.Worker.Source)
	p := daemonproto.OutsideDecisionPublishParams{Version: 1, ExpectedProviderNamespace: f.p.ExpectedProviderNamespace, Authority: f.p.Authority, OutcomeID: f.p.OutcomeID, SelectedEventID: f.p.Event.EventID, Payload: payload}
	p.RequestDigest, err = daemonproto.OutsideDecisionPublicationDigest(source, p.OutcomeID, p.SelectedEventID, p.Payload)
	if err != nil {
		t.Fatal(err)
	}
	selected, err := executor.DecodeOutsideDecisionSelected(f.p.Event.Payload)
	if err != nil {
		t.Fatal(err)
	}
	selected.RequestDigest = p.RequestDigest
	f.p.Event.Payload, err = json.Marshal(selected)
	if err != nil {
		t.Fatal(err)
	}
	f.p.PublicationDigest = p.RequestDigest
	f.p.EventDigest, err = daemonproto.OutsideDecisionEventDigest(f.p.Event)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.l.AuthorizeDecisionSelection(f.ctx, f.s, f.p); err != nil {
		t.Fatal(err)
	}
	first, err := f.l.PublishDecision(f.ctx, f.s, p, publicationPause)
	if err != nil {
		t.Fatalf("native publication rejected frozen event: %v", err)
	}
	again, err := f.l.PublishDecision(f.ctx, f.s, p, func(context.Context, storage.Store, executor.EscalationEvent) error {
		return errors.New("publication replayed effect")
	})
	if err != nil || first.Receipt != again.Receipt {
		t.Fatalf("native publication replay: %v", err)
	}
	var decision daemonproto.OutsideDecisionView
	if err := f.s.WithTx(f.ctx, func(tx storage.Store) error {
		record, err := tx.(storage.DecisionRepository).ReadTaskDecision(f.ctx, first.Receipt.DecisionID)
		decision = record.Decision
		return err
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(decision)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := daemonproto.DecodeOutsideDecisionView(raw)
	if err != nil || decoded.Question != event.Question {
		t.Fatalf("persisted question changed: %v %q", err, decoded.Question)
	}
	var count int
	if err := f.s.DB().QueryRow(`SELECT count(*) FROM task_decisions`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("decision count: %d %v", count, err)
	}
	return decoded
}

func TestExternalEffectDiagnosticPublication(t *testing.T) {
	if !isolatedDiagnosticPublication(t) {
		return
	}
	ws, lease, realGit := diagnosticPublicationWorkspace(t)
	private := "https://alice:opaque-passphrase@proxy.invalid/ decoded@login@host: Permission denied (publickey). /srv/private-client/opaque-login.gitconfig"
	if got := redaction.EnvValues(os.Environ()); len(got) != 0 {
		t.Fatalf("fixture credentials unexpectedly registered: %q", got)
	}
	input := "causal-marker " + private + " " + strings.Repeat("é", 1400) + " full-tail-marker\n"
	// Admission enumerates the checked census with cat-file. Match the
	// inventory flag so an owned-object batch cannot satisfy the injection.
	installDiagnosticGit(t, "case \" $* \" in *\" cat-file --batch-all-objects \"*) printf '%s' "+diagnosticQuote(input)+" >&2; exit 23 ;; esac\nexec "+diagnosticQuote(realGit)+" \"$@\"\n")
	ctx := diagnosticProductionPolicies(t.Context(), []string{ws.RootDir})
	command, logs, cause := diagnosticObservedFailure(t, ctx, ws, lease)
	if command.Subcommand != "cat-file" || command.ArgvClass != "object_enumeration" || command.ExitCode == nil || *command.ExitCode != 23 || !command.StderrComplete {
		t.Fatalf("command facts: %+v", command)
	}
	if !strings.Contains(command.Stderr, "full-tail-marker") || !strings.Contains(logs, "full-tail-marker") {
		t.Fatal("full bounded cause/log lost detail beyond question cutoff")
	}
	f := selectionFixture(t)
	event := diagnosticFrozenEvent(t, f, cause)
	decision := diagnosticPublishFrozen(t, f, event)
	for _, text := range []string{command.Stderr, logs, event.Question, decision.Question} {
		for _, secret := range []string{"alice", "opaque-passphrase", "decoded@login", "private-client", "opaque-login.gitconfig"} {
			if strings.Contains(text, secret) {
				t.Fatalf("credential/path reached public diagnostics: %q", text)
			}
		}
		if !strings.Contains(text, "causal-marker") {
			t.Fatalf("sanitation destroyed attribution: %q", text)
		}
	}
	for _, head := range []string{"EXTERNAL_EFFECT_CHECK_UNAVAILABLE", "reason=baseline_unreadable", "phase=baseline", "read=object_inventory", "git=cat-file", "argv_class=object_enumeration", "exit=23"} {
		if !strings.Contains(event.Question, head) {
			t.Fatalf("question lost attribution head %q: %q", head, event.Question)
		}
	}
	if strings.Contains(event.Question, "full-tail-marker") {
		t.Fatal("verbose frozen question was not shortened")
	}
	invalid := decision
	invalid.Question = strings.Repeat("x", 513)
	raw, _ := json.Marshal(invalid)
	if _, err := daemonproto.DecodeOutsideDecisionView(raw); err == nil {
		t.Fatal("outside-decision bound was weakened")
	}
}

func TestExternalEffectProbeCacheAcrossRootPolicies(t *testing.T) {
	if !isolatedDiagnosticPublication(t) {
		return
	}
	ws, lease, _ := diagnosticPublicationWorkspace(t)
	probeLog := filepath.Join(t.TempDir(), "probes")
	input := "fatal: bad config /repo/A/private-client/opaque.gitconfig line 7 causal-marker\n"
	binary := installDiagnosticGit(t, "printf 'probe\\n' >> "+diagnosticQuote(probeLog)+"\nprintf '%s' "+diagnosticQuote(input)+" >&2\nexit 23\n")
	a := diagnosticProductionPolicies(t.Context(), []string{"/repo/A"})
	first := gitcompat.Check(a, binary, ws.RootDir, os.Environ())
	var initial *gitcompat.DiagnosticError
	if !errors.As(first, &initial) || !initial.StderrComplete || initial.StderrWithheldReason != "" || !strings.Contains(initial.Stderr, "causal-marker") {
		t.Fatalf("complete cache population missing: %v", first)
	}
	for _, roots := range [][]string{{"/repo/B"}, nil} {
		ctx := diagnosticProductionPolicies(t.Context(), roots)
		command, logs, cause := diagnosticObservedFailure(t, ctx, ws, lease)
		if command.ExitCode == nil || *command.ExitCode != 23 || command.Subcommand != "--version" || command.ArgvClass != "compatibility_probe" || !command.StderrComplete || command.StderrWithheldReason != "" {
			t.Fatalf("cached command facts: %+v", command)
		}
		f := selectionFixture(t)
		event := diagnosticFrozenEvent(t, f, cause)
		decision := diagnosticPublishFrozen(t, f, event)
		for _, text := range []string{initial.Stderr, command.Stderr, logs, event.Question, decision.Question} {
			if strings.Contains(text, "private-client") || strings.Contains(text, "opaque.gitconfig") || strings.Contains(text, "<root>") || !strings.Contains(text, "<path>") || !strings.Contains(text, "causal-marker") {
				t.Fatalf("cache crossed root policies: roots=%q output=%q", roots, text)
			}
		}
	}
	probeFiles, err := os.OpenRoot(filepath.Dir(probeLog))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = probeFiles.Close() }() // Root close is cleanup; the probe-log read is checked below.
	data, err := probeFiles.ReadFile(filepath.Base(probeLog))
	if err != nil || string(data) != "probe\n" {
		t.Fatalf("probe count changed: %q %v", data, err)
	}
}

func TestExternalEffectInheritedProbeWithholding(t *testing.T) {
	if !isolatedDiagnosticPublication(t) {
		return
	}
	ws, lease, _ := diagnosticPublicationWorkspace(t)
	if got := redaction.SanitizeDiagnostic("unregistered-causal-prefix"); got != "unregistered-causal-prefix" {
		t.Fatalf("withholding fixture would be masked independently: %q", got)
	}
	peers := diagnosticInheritedListener(t)
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	probeLog := filepath.Join(t.TempDir(), "probes")
	git := installDiagnosticGit(t, "printf 'probe\\n' >> "+diagnosticQuote(probeLog)+"\nEFFECT_PUBLICATION_HELPER=parent exec "+diagnosticQuote(binary)+"\n")
	a := diagnosticProductionPolicies(t.Context(), []string{"/repo/A"})
	doneA := make(chan error, 1)
	go func() { doneA <- gitcompat.Check(a, git, ws.RootDir, os.Environ()) }()
	peers.ready(t)
	joined := make(chan struct{}, 1)
	b := diagnosticProductionPolicies(diagnosticCacheWaitContext{Context: t.Context(), joined: joined}, []string{"/repo/B"})
	doneB := make(chan error, 1)
	go func() { doneB <- gitcompat.Check(b, git, ws.RootDir, os.Environ()) }()
	select {
	case <-joined:
	case <-time.After(12 * time.Second):
		t.Fatal("in-flight cache consumer did not join")
	}
	if _, err := fmt.Fprintln(peers.parent, "exit"); err != nil {
		t.Fatal(err)
	}
	if line, err := peers.parentReader.ReadString('\n'); err != nil || line != "exiting\n" {
		t.Fatalf("exit-23 receipt: %q %v", line, err)
	}
	var initialFacts []*gitcompat.DiagnosticError
	for _, done := range []chan error{doneA, doneB} {
		var result error
		select {
		case result = <-done:
		case <-time.After(12 * time.Second):
			t.Fatal("nonzero inherited probe join watchdog")
		}
		var facts *gitcompat.DiagnosticError
		var refusal *gitcompat.RequirementError
		if !errors.As(result, &facts) || !errors.As(result, &refusal) || refusal.Reason != "version_probe_failed" || facts.ExitCode == nil || *facts.ExitCode != 23 {
			t.Fatalf("inherited probe verdict changed: %v", result)
		}
		initialFacts = append(initialFacts, facts)
	}
	if _, err := fmt.Fprintln(peers.holder, "echo"); err != nil {
		t.Fatal(err)
	}
	if line, err := peers.holderReader.ReadString('\n'); err != nil || line != "held\n" {
		t.Fatalf("descendant did not retain stderr through join: %q %v", line, err)
	}
	for _, roots := range [][]string{{"/repo/B"}, nil} {
		ctx := diagnosticProductionPolicies(t.Context(), roots)
		facts, logs, cause := diagnosticObservedFailure(t, ctx, ws, lease)
		f := selectionFixture(t)
		event := diagnosticFrozenEvent(t, f, cause)
		decision := diagnosticPublishFrozen(t, f, event)
		for _, text := range []string{facts.Stderr, logs, event.Question, decision.Question} {
			if strings.Contains(text, "unregistered-causal-prefix") || !strings.Contains(text, "capture_incomplete") {
				t.Fatalf("INCOMPLETE_CAPTURE_DISCLOSURE: incomplete prefix reached public/cache carrier: %q", text)
			}
		}
	}
	for _, facts := range initialFacts {
		if facts.StderrComplete || facts.StderrTruncated || facts.StderrWithheldReason != "capture_incomplete" || strings.Contains(facts.Error(), "unregistered-causal-prefix") {
			t.Fatalf("inherited probe/cache receipt: %v", facts)
		}
	}
	probeFiles, err := os.OpenRoot(filepath.Dir(probeLog))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = probeFiles.Close() }() // Root close is cleanup; the probe-log read is checked below.
	data, err := probeFiles.ReadFile(filepath.Base(probeLog))
	if err != nil || string(data) != "probe\n" {
		t.Fatalf("withholding changed negative caching: %q %v", data, err)
	}
	if _, err := fmt.Fprintln(peers.holder, "exit"); err != nil {
		t.Fatal(err)
	}
	if line, err := peers.holderReader.ReadString('\n'); err != nil || line != "exiting\n" {
		t.Fatalf("holder release receipt: %q %v", line, err)
	}
	_ = peers.holder.Close()
	peers.holder = nil
	installDiagnosticGit(t, "printf 'unregistered-causal-prefix\\n' >&2\nexit 23\n")
	facts, logs, cause := diagnosticObservedFailure(t, a, ws, lease)
	f := selectionFixture(t)
	event := diagnosticFrozenEvent(t, f, cause)
	decision := diagnosticPublishFrozen(t, f, event)
	for _, text := range []string{facts.Stderr, logs, event.Question, decision.Question} {
		if !strings.Contains(text, "unregistered-causal-prefix") {
			t.Fatalf("complete exit-23 control lost causal stderr: %q", text)
		}
	}
	if !facts.StderrComplete || facts.ExitCode == nil || *facts.ExitCode != 23 {
		t.Fatalf("complete control lost facts: %+v", facts)
	}
}

func TestExternalEffectNativeConfigPathPrivacy(t *testing.T) {
	if !isolatedDiagnosticPublication(t) {
		return
	}
	ws, lease, _ := diagnosticPublicationWorkspace(t)
	foreign := filepath.Join(t.TempDir(), "private client", "opaque-login.gitconfig")
	if err := os.MkdirAll(filepath.Dir(foreign), 0700); err != nil {
		t.Fatal(err)
	}
	configFiles, err := os.OpenRoot(filepath.Dir(foreign))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = configFiles.Close() }() // Root close is cleanup; the config write is checked below.
	if err := configFiles.WriteFile(filepath.Base(foreign), []byte("[broken\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", foreign)
	ctx := diagnosticProductionPolicies(t.Context(), []string{ws.RootDir})
	facts, logs, cause := diagnosticObservedFailure(t, ctx, ws, lease)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	if facts.Subcommand != "remote" || facts.ExitCode == nil || *facts.ExitCode == 0 || !facts.StderrComplete {
		t.Fatalf("native config error lost command facts: %+v", facts)
	}
	f := selectionFixture(t)
	event := diagnosticFrozenEvent(t, f, cause)
	decision := diagnosticPublishFrozen(t, f, event)
	for _, text := range []string{facts.Stderr, logs, event.Question, decision.Question} {
		if strings.Contains(text, "private client") || strings.Contains(text, "opaque-login.gitconfig") || strings.Contains(text, foreign) || !strings.Contains(text, "<path>") || !strings.Contains(text, "bad config line") {
			t.Fatalf("native foreign filename escaped or lost cause: %q", text)
		}
	}
}
