package executor

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io/fs"
	"os"
	"sort"
	"strings"
	"testing"
)

// This guard checks direct syntax, including inactive build tags. It deliberately
// requires the canonical loss winner body; it does not claim arbitrary data flow.
func TestNoTerminalCallOutsideFinalizer(t *testing.T) {
	root, err := os.OpenRoot("../..")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	sources := map[string]string{}
	sourceFS := root.FS()
	for _, directory := range []string{"core/executor", "core/worker", "internal/daemon/scheduler"} {
		err = fs.WalkDir(sourceFS, directory, func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				return nil
			}
			normalized := strings.TrimPrefix(name, "core/")
			if !strings.HasPrefix(normalized, "executor/") && !strings.HasPrefix(normalized, "worker/workflow") && !strings.HasPrefix(normalized, "worker/run_once") && normalized != "worker/lease_loss.go" && normalized != "worker/lease_renewal.go" && normalized != "worker/loop.go" && normalized != "worker/loop_lease_loss.go" && normalized != "worker/workspace_lease.go" {
				return nil
			}
			data, err := fs.ReadFile(sourceFS, name)
			if err != nil {
				return err
			}
			sources[normalized] = string(data)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	for _, problem := range finalizerGuardProblems(sources) {
		t.Error(problem)
	}
	for _, tc := range []struct{ name, file, extra, want string }{
		{"legacy sibling bypass", "executor/event_legacy.go", "package executor; func bypass(){source.Complete(ctx,token,result)}", "terminal call outside RunFinalizer"},
		{"unprepared legacy forwarding", "executor/event_legacy.go", "package executor; func (s *LegacyEventSink) deliverTerminal(){s.ports.Source.Complete(ctx,token,result)}", "terminal forwarding lacks frozen finalizer capability"},
		{"ordinary policy", "executor/runtime_control.go", "package executor; func policy() { if gate.Accepted { _ = TerminalPayload{} }; SaveWorkspaceCheckpointMetered(ctx, store, cp, recovery); r.transition(StateGate); _ = ExecutionAttemptContext(ctx, cap) }", ""},
		{"delegate", "executor/runtime_control.go", "package executor; func delegate() { _ = r.finalizer.Finalize(ctx, request); _ = r.finalizer.Check(ctx, cause) }", ""},
		{"complete", "executor/runtime_control.go", "package executor; func bypass() { source.Complete(ctx, token, result) }", "terminal call outside RunFinalizer"},
		{"drain fail bypass", "executor/runtime_control.go", "package executor; func bypass(){port.FailWithDrain(ctx,token,reason,drain)}", "terminal call outside RunFinalizer"},
		{"drain escalate method", "worker/workflow_retry.go", "package worker; var bypass=port.EscalateWithDrain", "terminal call outside RunFinalizer"},
		{"fail", "executor/runtime_control.go", "package executor; func bypass() { source.Fail(ctx, token, reason) }", "terminal call outside RunFinalizer"},
		{"escalate method value", "executor/runtime_control.go", "package executor; var bypass = source.Escalate", "terminal call outside RunFinalizer"},
		{"indirect report", "executor/runtime_control.go", "package executor; func bypass() { FailProgressReport(ctx, source, token, id, cause) }", "terminal call outside RunFinalizer"},
		{"context", "executor/runtime_control.go", "package executor; func bypass() { context.WithoutCancel(ctx) }", "outcome or loss decision outside RunFinalizer"},
		{"precedence", "executor/runtime_control.go", "package executor; func bypass() { if ConfirmedOutcomePrecedesLoss(err) { return } }", "outcome or loss decision outside RunFinalizer"},
		{"raw loss", "executor/runtime_control.go", "package executor; func bypass() { if errors.Is(err, ErrLeaseLost) { return } }", "outcome or loss decision outside RunFinalizer"},
		{"latch write", "executor/runtime_control.go", "package executor; func bypass() { r.terminalConfirmed = true }", "outcome or loss decision outside RunFinalizer"},
		{"retention bypass", "executor/runtime_control.go", "package executor; func bypass() { p.Cleanup(ctx, ws) }", "outcome or loss decision outside RunFinalizer"},
		{"inactive tag", "executor/runtime_control.go", "//go:build unused_guard_probe\n\npackage executor; var bypass = source.Fail", "terminal call outside RunFinalizer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := cloneFinalizerSources(sources)
			input[tc.file] = tc.extra
			problems := finalizerGuardProblems(input)
			if tc.want == "" {
				if len(problems) != 0 {
					t.Fatalf("positive control rejected: %v", problems)
				}
			} else if !strings.Contains(strings.Join(problems, "\n"), tc.want) {
				t.Fatalf("negative control escaped: %v", problems)
			}
		})
	}
	for _, surface := range []string{"worker/workflow_control.go", "worker/loop.go", "worker/loop_lease_loss.go"} {
		t.Run("report bypass "+surface, func(t *testing.T) {
			input := cloneFinalizerSources(sources)
			if input[surface] == "" {
				input[surface] = "package worker\n"
			}
			for _, control := range []struct{ body, want string }{
				{"source.Complete(ctx,token,result)", "terminal call outside RunFinalizer"},
				{"source.Fail(ctx,token,reason)", "terminal call outside RunFinalizer"},
				{"_ = source.Escalate", "terminal call outside RunFinalizer"},
				{"alias.FailProgressReport(ctx,source,token,id,cause)", "terminal call outside RunFinalizer"},
				{"context.WithoutCancel(ctx)", "outcome or loss decision outside RunFinalizer"},
				{"if terminalConfirmed {return}", "outcome or loss decision outside RunFinalizer"},
				{"p.Cleanup(ctx,ws)", "outcome or loss decision outside RunFinalizer"},
			} {
				probe := cloneFinalizerSources(input)
				probe[surface] += "\nfunc guardBypass(){ " + control.body + " }\n"
				if !strings.Contains(strings.Join(finalizerGuardProblems(probe), "\n"), control.want) {
					t.Fatalf("negative control escaped: %s", control.body)
				}
			}
		})
	}
	for _, tc := range []struct{ name, file, extra, want string }{
		{"workflow delegation", "worker/workflow_control.go", "package worker; func delegate(){ w.finalizer.Prepare(ctx,request); w.finalizer.Finalize(ctx,request); w.finalizer.Check(ctx,cause) }", ""},
		{"workflow ordinary attempt", "worker/workflow_control.go", "package worker; func ordinary(){ ExecutionAttemptContext(ctx,cap); SaveWorkspaceCheckpointMetered(ctx,store,cp,recovery) }", ""},
		{"workflow cleanup bypass", "worker/workflow_control.go", "package worker; func bypass(){ provisioner.Cleanup(ctx,ws) }", "outcome or loss decision outside RunFinalizer"},
		{"workflow raw precedence", "worker/workflow_control.go", "package worker; func bypass(){ if ConfirmedOutcomePrecedesLoss(err){return} }", "outcome or loss decision outside RunFinalizer"},
		{"heartbeat confirmed check", "worker/loop_lease_loss.go", "\nfunc bypass(){ if h.outcome.Confirmed(){return}; h.Lose(reason,cause) }", "outcome or loss decision outside RunFinalizer"},
		{"heartbeat publication bypass", "worker/loop_lease_loss.go", "\nfunc bypass(){ w.publishLoss(ctx,loss) }", "heartbeat loss decision outside RunFinalizer"},
		{"heartbeat direct recording", "worker/loop_lease_loss.go", "\nfunc bypass(){ reporter.ReportLeaseLoss(ctx,loss) }", "heartbeat loss decision outside RunFinalizer"},
		{"heartbeat cancel bypass", "worker/loop_lease_loss.go", "\nfunc bypass(){ h.cancel(cause) }", "heartbeat loss decision outside RunFinalizer"},
		{"workflow inactive tag", "worker/workflow_control.go", "//go:build unused_guard_probe\n\npackage worker; var bypass=source.Escalate", "terminal call outside RunFinalizer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := cloneFinalizerSources(sources)
			if strings.HasPrefix(tc.extra, "\n") {
				input[tc.file] += tc.extra
			} else {
				input[tc.file] = tc.extra
			}
			problems := finalizerGuardProblems(input)
			if tc.want == "" {
				if len(problems) != 0 {
					t.Fatalf("positive control rejected: %v", problems)
				}
			} else if !strings.Contains(strings.Join(problems, "\n"), tc.want) {
				t.Fatalf("negative control escaped: %v", problems)
			}
		})
	}
	for _, tc := range []struct{ name, before, after, want string }{
		{"extra handle latch", "type LeaseHandle struct {", "type LeaseHandle struct { terminalConfirmed bool;", "handle outcome decision outside RunFinalizer"},
		{"loss bypass beside delegate", "loss := executor.LeaseLoss{ExecutionID: h.binding.ExecutionID", "if reason == executor.LeaseLossCancelled { h.cancel(cause) }; loss := executor.LeaseLoss{ExecutionID: h.binding.ExecutionID", "handle loss decision outside RunFinalizer"},
		{"refusal bypasses renewal arbitration", "return h.lose(loss.Loss.Reason, cause, true, false)", "return h.Lose(loss.Loss.Reason, cause)", "handle loss decision outside RunFinalizer: loseRenewalRefusal"},
		{"local expiry bypasses deadline", "return h.lose(reason, cause, true, reason == executor.LeaseLossExpired)", "return h.lose(reason, cause, true, false)", "handle loss decision outside RunFinalizer: loseRenewal"},
		{"entry admits unconfirmed grant", "h.loseRenewal(executor.LeaseLossRenewalUnavailable, cause)", "return nil", "handle loss decision outside RunFinalizer: refuseManagedEntry"},
		{"false cleanup", "return h.outcome.CanCleanup()", "return true", "handle outcome decision outside RunFinalizer"},
		{"local stop bypass", "deferStop := h.outcome.DeferLocalStop(cause, h.reportFactsLocked())", "deferStop := h.delivery != nil", "handle loss decision outside RunFinalizer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := cloneFinalizerSources(sources)
			original := input["worker/lease_loss.go"]
			input["worker/lease_loss.go"] = strings.Replace(original, tc.before, tc.after, 1)
			if original == input["worker/lease_loss.go"] {
				t.Fatal("control mutation did not apply")
			}
			if !strings.Contains(strings.Join(finalizerGuardProblems(input), "\n"), tc.want) {
				t.Fatal("handle control escaped guard")
			}
		})
	}
	for _, file := range []string{"executor/runtime.go", "worker/lease_loss.go", "worker/lease_renewal.go", "executor/run_finalizer.go", "executor/run_finalizer_outcome.go", "worker/workflow.go", "worker/loop.go", "worker/loop_lease_loss.go"} {
		t.Run("missing "+file, func(t *testing.T) {
			input := cloneFinalizerSources(sources)
			delete(input, file)
			if len(finalizerGuardProblems(input)) == 0 {
				t.Fatal("missing corpus escaped guard")
			}
		})
	}
}
func cloneFinalizerSources(sources map[string]string) map[string]string {
	copy := make(map[string]string, len(sources))
	for name, source := range sources {
		copy[name] = source
	}
	return copy
}
func finalizerGuardProblems(sources map[string]string) []string {
	var problems []string
	for _, name := range []string{"executor/runtime.go", "worker/lease_loss.go", "worker/lease_renewal.go", "executor/run_finalizer.go", "executor/run_finalizer_outcome.go", "worker/workflow.go", "worker/loop.go", "worker/loop_lease_loss.go"} {
		if sources[name] == "" {
			problems = append(problems, "missing finalizer guard corpus: "+name)
		}
	}
	paths := make([]string, 0, len(sources))
	for name := range sources {
		paths = append(paths, name)
	}
	sort.Strings(paths)
	declarations := map[string]int{}
	for _, name := range paths {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		set := token.NewFileSet()
		file, err := parser.ParseFile(set, name, sources[name], 0)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		ast.Inspect(file, func(node ast.Node) bool {
			if typ, ok := node.(*ast.TypeSpec); ok && (typ.Name.Name == "RunFinalizer" || typ.Name.Name == "TerminalOutcomeLatch") {
				declarations[typ.Name.Name]++
				expected := "executor/run_finalizer.go"
				if typ.Name.Name == "TerminalOutcomeLatch" {
					expected = "executor/run_finalizer_outcome.go"
				}
				if name != expected {
					problems = append(problems, "outcome owner outside designated file: "+name)
				}
			}
			return true
		})
		runtime := strings.HasPrefix(name, "executor/runtime")
		orchestration := runtime || strings.HasPrefix(name, "worker/run_once") || strings.HasPrefix(name, "executor/event_") || strings.HasPrefix(name, "worker/workflow") || name == "worker/loop.go" || name == "worker/loop_lease_loss.go" || name == "worker/workspace_lease.go"
		if orchestration {
			ast.Inspect(file, func(node ast.Node) bool {
				category := ""
				function := finalizerEnclosingFunction(file, node)
				switch n := node.(type) {
				case *ast.SelectorExpr:
					switch n.Sel.Name {
					case "Complete", "Fail", "Escalate", "FailWithDrain", "EscalateWithDrain", "ReportExecutionTimeout", "FailProgressReport", "failAndEscalate", "prepareTerminal", "preparingSource":
						category = "terminal call outside RunFinalizer"
						if name == "executor/event_legacy.go" && function == "deliverTerminal" && (finalizerNodeText(n.X) == "s.ports.Source" || finalizerNodeText(n.X) == "port" && strings.Contains(sources[name], "s.ports.Source.(ProcessDrainReporter)")) {
							category = ""
						}
					case "ReportLeaseLoss":
						if (name != "worker/loop_lease_loss.go" || function != "publishLoss") && (name != "worker/run_once_loss.go" || function != "publishRunLoss") {
							category = "heartbeat loss decision outside RunFinalizer"
						}
					case "Err":
						if name == "worker/loop_lease_loss.go" && function == "runTask" {
							category = "outcome or loss decision outside RunFinalizer"
						}
					case "Confirmed":
						category = "outcome or loss decision outside RunFinalizer"
					case "Prepare":
						if finalizerNodeText(n.X) != "w.finalizer" && finalizerNodeText(n.X) != "runner.finalizer" {
							category = "outcome or loss decision outside RunFinalizer"
						}
					case "WithoutCancel", "WithTimeout", "WithDeadline":
						administrative := (name == "worker/loop.go" && (function == "runTaskBody" || function == "heartbeatLoop" || function == "Run" || function == "pollTasks" || function == "register" || function == "registerWithRetry")) || (name == "worker/loop_lease_loss.go" && function == "publishLoss") || (strings.HasPrefix(name, "worker/workflow") && function == "retryWorkflowGate")
						administrative = administrative || (name == "worker/run_once_body.go" && function == "runBody") || (name == "worker/run_once_loss.go" && function == "publishRunLoss") || (name == "worker/run_once_renewal.go" && (function == "declineRunAdmission" || function == "runRenewalCadence")) || (name == "worker/run_once_renewal_events.go" && function == "run") || (name == "executor/event_session.go" && function == "Drain")
						if !administrative {
							category = "outcome or loss decision outside RunFinalizer"
						}
					case "Cleanup":
						if name != "worker/workspace_lease.go" || function != "Cleanup" || finalizerNodeText(n.X) != "p.provider" {
							category = "outcome or loss decision outside RunFinalizer"
						}
					case "DeleteCheckpoint":
						if name != "executor/event_legacy.go" || function != "deliverCheckpoint" || finalizerNodeText(n.X) != "s.ports.Checkpoints" {
							category = "outcome or loss decision outside RunFinalizer"
						}
					case "Publish", "DeleteCheckpointMetered", "deleteCheckpoint", "deleteWorkflowCheckpoint", "doCleanup", "CanCleanup", "Snapshot", "terminalConfirmed", "terminalAccepted", "terminalOutcome", "terminalDelivery", "InspectionConfirmed", "TerminalConfirmed", "CheckpointRemoved":
						category = "outcome or loss decision outside RunFinalizer"
					case "Accepted":
						if strings.Contains(finalizerNodeText(n.X), "outcome") || strings.Contains(finalizerNodeText(n.X), "latch") {
							category = "outcome or loss decision outside RunFinalizer"
						}
					case "cancel", "observe", "releasePermit", "leaseLossObserver":
						if name == "worker/loop_lease_loss.go" && function != "publishLoss" && function != "SetLeaseLossObserver" {
							category = "heartbeat loss decision outside RunFinalizer"
						}
					case "publishLoss":
						if name != "worker/loop_lease_loss.go" || function != "captureExecution" {
							category = "heartbeat loss decision outside RunFinalizer"
						}
					}
				case *ast.StarExpr:
					if finalizerNodeText(n.X) == "TerminalOutcomeLatch" || finalizerNodeText(n.X) == "executor.TerminalOutcomeLatch" {
						category = "outcome or loss decision outside RunFinalizer"
					}
				case *ast.Ident:
					switch n.Name {
					case "ReportExecutionTimeout", "FailProgressReport", "failAndEscalate", "prepareTerminal", "preparingSource":
						category = "terminal call outside RunFinalizer"
					case "ConfirmedOutcomePrecedesLoss", "leaseLossCause", "terminalConfirmed", "legacyAccepted", "NewTerminalOutcomeLatch", "TerminalOutcomeLatchFromContext":
						category = "outcome or loss decision outside RunFinalizer"
					case "LeaseLossFromContext", "ErrLeaseLost", "LeaseLostError":
						ordinary := ((name == "worker/workflow_checkpoint.go" && function == "saveWorkflowCheckpoint") || (name == "worker/workspace_lease.go" && function == "Cleanup")) || (name == "worker/loop.go" && (function == "runTaskBody" || function == "workerCancellationError"))
						if !ordinary {
							category = "outcome or loss decision outside RunFinalizer"
						}
					}
				}
				if category != "" {
					problems = append(problems, fmt.Sprintf("%s: %s", set.Position(node.Pos()), category))
				}
				return true
			})
		}
		if name == "executor/event_legacy.go" {
			for _, decl := range file.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "deliverTerminal" {
					body := finalizerNodeText(fn.Body)
					guard := strings.Index(body, "validatePreparedRunEvent(ctx, p.TerminalPayload)")
					report := strings.Index(body, "s.ports.Source.Complete")
					if guard < 0 || report < 0 || guard > report {
						problems = append(problems, "terminal forwarding lacks frozen finalizer capability")
					}
				}
			}
		}
		if name == "worker/loop_lease_loss.go" {
			required := map[string]string{"runTask": "executor.ResolveRunOutcome(ctx, err)", "consumeHeartbeat": "h.Lose(loss.Reason, nil)", "refuseHeartbeat": "h.Lose(executor.LeaseLossHeartbeatRefused, cause)", "captureExecution": "w.publishLoss(parent, loss)"}
			for _, decl := range file.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok {
					if delegate := required[fn.Name.Name]; delegate != "" {
						if !strings.Contains(finalizerNodeText(fn.Body), delegate) {
							problems = append(problems, "outcome or loss decision outside RunFinalizer: missing "+fn.Name.Name+" delegation")
						}
						delete(required, fn.Name.Name)
					}
				}
			}
			if len(required) != 0 {
				problems = append(problems, "missing heartbeat or caller outcome delegation")
			}
		}

		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			expected := ""
			switch {
			case name == "worker/loop.go" && fn.Name.Name == "workerCancellationError":
				expected = canonicalWorkerCancellation
			case name == "worker/loop_lease_loss.go" && fn.Name.Name == "consumeHeartbeat":
				expected = canonicalHeartbeatCandidates
			case name == "worker/loop_lease_loss.go" && fn.Name.Name == "refuseHeartbeat":
				expected = canonicalHeartbeatRefusal
			}
			if expected != "" && !canonicalFinalizerBody(finalizerNodeText(fn.Body), expected) {
				problems = append(problems, "outcome or loss decision outside RunFinalizer: noncanonical "+fn.Name.Name)
			}
		}
		if name == "worker/lease_loss.go" {
			problems = append(problems, handleFinalizerProblems(file)...)
		}
		if name == "worker/lease_renewal.go" {
			reads := 0
			ast.Inspect(file, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok && finalizerNodeText(call.Fun) == "c.handle.outcome.Accepted" {
					reads++
				}
				return true
			})
			if reads != 2 {
				problems = append(problems, "renewal acceptance checks must delegate twice")
			}
		}
	}
	for _, typ := range []string{"RunFinalizer", "TerminalOutcomeLatch"} {
		if declarations[typ] != 1 {
			problems = append(problems, fmt.Sprintf("%s declarations = %d want 1", typ, declarations[typ]))
		}
	}
	return problems
}
func handleFinalizerProblems(file *ast.File) []string {
	var problems []string
	ownerPointers := 0
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.TypeSpec:
			if node.Name.Name == "LeaseHandle" {
				if fields, ok := node.Type.(*ast.StructType); ok {
					for _, field := range fields.Fields.List {
						if finalizerNodeText(field.Type) == "*executor.TerminalOutcomeLatch" {
							ownerPointers += len(field.Names)
						}
					}
				}
			}
		case *ast.Ident:
			if node.Name == "terminalConfirmed" || node.Name == "terminalAccepted" || node.Name == "terminalKind" || node.Name == "legacyAccepted" {
				problems = append(problems, "handle outcome decision outside RunFinalizer")
			}
		case *ast.SelectorExpr:
			if node.Sel.Name == "Confirmed" || node.Sel.Name == "Accepted" || node.Sel.Name == "Snapshot" {
				problems = append(problems, "handle outcome decision outside RunFinalizer")
			}
			if finalizerNodeText(node) == "h.loss" {
				problems = append(problems, "handle outcome decision outside RunFinalizer")
			}
		}
		return true
	})
	if ownerPointers != 1 {
		problems = append(problems, "handle outcome decision outside RunFinalizer: owner pointers")
	}
	required := map[string]string{"beginTerminal": "h.outcome.BeginReport", "ConfirmTerminal": "h.outcome.Acknowledge", "CanCleanup": "h.outcome.CanCleanup", "LossError": "h.outcome.LossError", "Retire": "h.outcome.Retire", "terminalAdmissionError": "h.outcome.AdmissionError"}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv == nil {
			continue
		}
		text := finalizerNodeText(fn.Body)
		if delegate := required[fn.Name.Name]; delegate != "" {
			if !strings.Contains(text, delegate+"(") {
				problems = append(problems, "handle outcome decision outside RunFinalizer: "+fn.Name.Name)
			}
			delete(required, fn.Name.Name)
		}
		if fn.Name.Name == "CanCleanup" && !canonicalFinalizerBody(text, "{ if h.parent.Err() != nil { h.localStop(context.Cause(h.parent)) }; h.mu.Lock(); defer h.mu.Unlock(); return h.outcome.CanCleanup() }") {
			problems = append(problems, "handle outcome decision outside RunFinalizer: cleanup")
		}
		if fn.Name.Name == "localStop" && !canonicalFinalizerBody(text, "{ h.mu.Lock(); deferStop := h.outcome.DeferLocalStop(cause, h.reportFactsLocked()); h.mu.Unlock(); if !deferStop { h.Lose(executor.LeaseLossCancelled, cause) } }") {
			problems = append(problems, "handle loss decision outside RunFinalizer: localStop")
		}
		if fn.Name.Name == "Lose" && !canonicalFinalizerBody(text, "{ return h.lose(reason, cause, false, false) }") {
			problems = append(problems, "handle loss decision outside RunFinalizer: Lose")
		}
		if fn.Name.Name == "loseRenewal" && !canonicalFinalizerBody(text, "{ return h.lose(reason, cause, true, reason == executor.LeaseLossExpired) }") {
			problems = append(problems, "handle loss decision outside RunFinalizer: loseRenewal")
		}
		if fn.Name.Name == "loseRenewalRefusal" && !canonicalFinalizerBody(text, "{ return h.lose(loss.Loss.Reason, cause, true, false) }") {
			problems = append(problems, "handle loss decision outside RunFinalizer: loseRenewalRefusal")
		}
		if fn.Name.Name == "refuseManagedEntry" && !canonicalFinalizerBody(text, canonicalHandleEntryRefusalBody) {
			problems = append(problems, "handle loss decision outside RunFinalizer: refuseManagedEntry")
		}
		if fn.Name.Name == "lose" {
			expected, _ := parser.ParseFile(token.NewFileSet(), "winner.go", "package worker; func lose() "+canonicalHandleLossBody, 0)
			body := expected.Decls[0].(*ast.FuncDecl).Body
			if text != finalizerNodeText(body) {
				problems = append(problems, "handle loss decision outside RunFinalizer: noncanonical winner")
			}
		}
	}
	if len(required) != 0 {
		problems = append(problems, "missing handle outcome delegation")
	}
	return problems
}
func finalizerNodeText(node ast.Node) string {
	var out bytes.Buffer
	_ = printer.Fprint(&out, token.NewFileSet(), node)
	return out.String()
}

const canonicalHandleLossBody = `{
 h.mu.Lock()
 if checkDeadline && !h.authorityDeadline.IsZero() {
  now := time.Now
  if h.authorityNow != nil { now = h.authorityNow }
  if now().Before(h.authorityDeadline) { h.mu.Unlock(); return false }
 }

 loss := executor.LeaseLoss{ExecutionID: h.binding.ExecutionID, TaskID: h.binding.TaskID, Lease: h.binding.Lease, Reason: reason, ObservedAt: time.Now().UTC()}
 candidate := &executor.LeaseLostError{Loss: loss, Err: cause}
 if !h.outcome.ObserveLoss(candidate, renewal) { h.mu.Unlock(); return false }
 h.state = leaseLost
 h.cancel(candidate)
 h.mu.Unlock()
 h.releasePermit()
 defer close(h.observed)
 if h.observe != nil { h.observe(loss) }
 return true
}`

const canonicalHandleEntryRefusalBody = `{
 h.loseRenewal(executor.LeaseLossRenewalUnavailable, cause)
 if loss := h.LossError(); loss != nil { return loss }
 if err := context.Cause(ctx); err != nil { return err }
 return &executor.LeaseLostError{Loss: executor.LeaseLoss{
  ExecutionID: h.binding.ExecutionID, TaskID: h.binding.TaskID, Lease: h.binding.Lease,
  Reason: executor.LeaseLossRenewalUnavailable, ObservedAt: time.Now().UTC(),
 }, Err: cause}
}`

func canonicalFinalizerBody(actual, source string) bool {
	file, err := parser.ParseFile(token.NewFileSet(), "body.go", "package worker; func body() "+source, 0)
	return err == nil && actual == finalizerNodeText(file.Decls[0].(*ast.FuncDecl).Body)
}

func finalizerEnclosingFunction(file *ast.File, node ast.Node) string {
	if node == nil {
		return ""
	}
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Pos() <= node.Pos() && node.End() <= fn.End() {
			return fn.Name.Name
		}
	}
	return ""
}

const canonicalWorkerCancellation = `{
	err = executor.ResolveRunOutcome(ctx, err)
	if errors.Is(err, executor.ErrLeaseLost) {
		return err
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return nil
}`

const canonicalHeartbeatCandidates = `{
	if err != nil || !response.OK {
		w.refuseHeartbeat(err)
		return
	}
	for _, loss := range response.LostLeases {
		if loss.ExecutionID == "" || loss.Lease.Token == "" || !validLossReason(loss.Reason) {
			w.refuseHeartbeat(errors.New("unusable heartbeat lease loss"))
			return
		}
		w.runs.mu.Lock()
		h := w.runs.handles[loss.ExecutionID]
		w.runs.mu.Unlock()
		if h == nil {
			continue
		} // A late notification cannot revoke a replacement.
		if loss.TaskID != h.binding.TaskID || loss.Lease != h.binding.Lease {
			w.refuseHeartbeat(errors.New("heartbeat loss identity mismatch"))
			return
		}
		h.Lose(loss.Reason, nil)
	}
}`

const canonicalHeartbeatRefusal = `{
	for _, h := range w.snapshotHandles() {
		// Settling still holds authority until its terminal report is confirmed.
		// Lose owns idempotence for lost and retired acquisitions.
		h.Lose(executor.LeaseLossHeartbeatRefused, cause)
	}
	select {
	case w.reregister <- struct{}{}:
	default:
	}
}`
