package pluginserver

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

type orderingKey struct {
	domain               string
	first, second, third string
}

type requestOrder struct {
	global     bool
	observer   bool // passive decision read, holds no resources between polls
	settlement bool // globally ordered except against passive observers
	keys       []orderingKey
}

type orderExtractor func(transport.Request) requestOrder

func globalOrder(transport.Request) requestOrder  { return requestOrder{global: true} }
func keylessOrder(transport.Request) requestOrder { return requestOrder{} }

var requestOrders = func() map[handlerKey]orderExtractor {
	orders := make(map[handlerKey]orderExtractor)
	add := func(component string, extract orderExtractor, methods ...string) {
		for _, method := range methods {
			id := key(component, method)
			if orders[id] != nil {
				panic("duplicate plugin request ordering classification")
			}
			orders[id] = extract
		}
	}
	// A lease request has no execution ID yet. Registration, leasing and
	// heartbeat share the worker-registration lane.
	add("daemon", fixedKey("worker_registration"), "worker_register", "worker_heartbeat", "worker_lease", "worker_deregister", "worker_liveness", "worker_list")
	add("daemon", byKey("worker", "execution_id"), "worker_resolve_run_binding", "worker_renew", "worker_decline", "worker_hold_workspace_recovery", "worker_ack", "worker_workflow_state", "worker_progress", "worker_output", "worker_complete", "worker_fail", "worker_escalate", "worker_gate_evaluation", "worker_run_state", "worker_artifact", "worker_artifact_inspect", "daemon_lock", "daemon_unlock")
	add("daemon", byNested("binding", "worker", "execution_id"), "worker_process_record")
	add("daemon", byNested("loss", "worker", "execution_id"), "worker_lease_lost")
	add("daemon", byKey("hold", "hold_id"), "worker_process_recovery_apply", "worker_release_hold")
	add("daemon", byNested("acquisition", "scheduler", "provider_namespace", "acquisition_id"), "scheduler_extend", "scheduler_ack", "scheduler_nack", "scheduler_fail", "scheduler_lease_lost", "scheduler_lifecycle_apply")
	add("daemon", schedulerTransferOrder, "scheduler_dispatch_transfer")
	add("daemon", schedulerCancelOrder, "scheduler_dispatch_cancel")
	add("daemon", schedulerLeaseOrder, "scheduler_lease")
	add("daemon", fixedKey("scheduler_frontier"), "scheduler_scope_recompute", "scheduler_scope_current", "scheduler_scope_on_item_complete")
	add("daemon", keylessOrder, "scheduler_dispatch_contract", "scheduler_lifecycle_contract", "scheduler_gate_evaluation", "scheduler_evaluate_transition", "run_contract", "dispatch_lifecycle_contract", "artifact_hook_contract", "hydrate_task", "task_get", "task_project_process_name", "task_dispatch_config", "prerequisite_check", "active_provenance", "workflow_start_state", "task_adhoc_scope", "task_range_position", daemonproto.MethodTaskAdhocFixPosition, "metrics", "costs_summary", "prompt_extract", "prompt_augment", "retry_classify", "retry_prompt", "list_queue")
	add("daemon", globalOrder, "scheduler_dispatch_reconcile", "lifecycle_workflow_state", "task_list_timed_out", "task_create", "task_adhoc_attach", "task_adhoc_contract", "maintenance_session_begin", "maintenance_session_resume", "maintenance_session_state", "maintenance_source_inventory", "maintenance_snapshot", "maintenance_progress", "workspace_recovery_holds", "outside_decision_contract", "outside_decision_context", "outside_decision_inventory", "dispatch_settlement_contract", "escalation_list_pending", "workspace_recovery_discard_held")
	add("daemon", dispatchOrder("binding"), "dispatch_lifecycle_open", "dispatch_lifecycle_read", "dispatch_lifecycle_apply", "dispatch_settlement_read", "dispatch_settlement_apply")
	add("daemon", dispatchOrder("lifecycle_binding"), "enqueue")
	add("daemon", byKey("preparation", "preparation_id"), "work_session_reserve", "work_session_release")
	add("daemon", byKey("task", "task_id"), "task_release_claim", "task_complete", "task_fail", "task_pause", "task_log_progress", "task_create_escalation", "work_session_begin", "task_reopen_for_redispatch", "task_restore_escalated")
	add("daemon", byKey("session", "session_id"), "work_session_end")
	// Pool coordination commands arrive in a witnessed envelope and mutate task
	// rows across operations, so they serialize globally; the contract is static.
	add("daemon", keylessOrder, "pool_task_contract", daemonproto.MethodLocalPendingEscalations, daemonproto.MethodEnvironmentProblems)
	add("daemon", globalOrder, "pool_task_apply", "pool_task_inspect", "pool_task_cancel", "pool_worktree_clearance_begin", "pool_worktree_clearance_end")
	// Reconcile reads use their own read-only transaction and refuse a snapshot
	// that changed between calls, so they need no lane.
	add("daemon", keylessOrder, daemonproto.MethodReconcileActions, daemonproto.MethodReconcilePrerequisites, daemonproto.MethodReconcileSnapshot, daemonproto.MethodReconcileObserveGate, daemonproto.MethodReconcileRuntime)
	add("daemon", adhocOrder, "task_adhoc_reserve", "task_adhoc_apply", "task_adhoc_inspect", "task_adhoc_release", "task_adhoc_cancel")
	add("daemon", byKey("outcome", "expected_provider_namespace", "outcome_id"), "outside_decision_publish", "outside_decision_publication_read", "outside_decision_selection_authorize", "outside_decision_selection_read")
	// Gate scripts return a verdict through the script protocol. Evaluation
	// and workflow transition do not persist worker or acquisition effects.
	add("gates", keylessOrder, "evaluate", "validate_binding", "workspace_root_contract", daemonproto.MethodLandVerificationPlan, daemonproto.MethodLandVerificationStatus, daemonproto.MethodLandVerificationReceipt, daemonproto.MethodLandSettle)
	// Git landing has its own project scope. The provider additionally locks
	// each allocation across processes and pins the target at the Git write.
	add(daemonproto.ComponentGitHost, byNested("scope", "git-land", "project"),
		daemonproto.MethodGitLandReadTarget, daemonproto.MethodGitLandPrepare, daemonproto.MethodGitLandApply, daemonproto.MethodGitLandRelease)
	add("workflows", keylessOrder, "list", "load", "transition")
	add("docs", keylessOrder, "list", "get")
	add("skills", keylessOrder, "list")
	add("plugin", keylessOrder, transport.MethodPing)
	add("tasks", taskOrder, "get", "update", "delete", "claim", "release", "log_progress", "complete")
	add("tasks", byKey("task", "task_id"), "unlock_legacy_completion_lock")
	add("tasks", keylessOrder, "list", "list_work_logs", "list_status_history", "list_gate_evaluations", "list_queue", "list_deps", "list_escalations")
	add("tasks", taskDependencyOrder, "add_dep")
	add("tasks", globalOrder, "remove_dep", "create", "batch")
	// Continuation settlement must serialize with both answer surfaces while
	// allowing passive decision observers to finish their polls.
	add("daemon", func(transport.Request) requestOrder {
		return requestOrder{global: true, settlement: true}
	}, daemonproto.MethodRunContinuationV1)
	add("tasks", decisionToolOrder, "resolve_escalation")
	add("projects", globalOrder, "list", "get", "create", "update", "delete")
	add("epics", globalOrder, "list", "get", "create", "update", "delete")
	add("journeys", globalOrder, "list", "get", "create", "update", "delete")
	add("releases", globalOrder, "list", "get", "create", "update", "delete", "archive", "unarchive", "add_dep", "remove_dep", "list_deps", "review", "suggest", "review_train")
	add("designs", globalOrder, "list", "get", "get_by_task", "create", "store", "update", "delete", "review", "status")
	add("decisions", globalOrder, "list", "get", "create", "search", "request")
	add("decisions", decisionToolOrder, "await", "answer", "cancel")
	add("knowledge", globalOrder, "decide", "get", "search", "relate", "context", "history")
	add("code", globalOrder, "review", "status", "attest", "attest_task")
	add("doc-regions", globalOrder, "list", "verify", "sync")
	add("tools", decisionToolOrder, "handle")
	add("storage", keylessOrder, daemonproto.MethodLandAdmit, daemonproto.MethodValidateTaskWorkflow)
	// Post-landing task completion serializes per canonical project.
	add("storage", byNested("scope", "landing", "project"), daemonproto.MethodLandSettle)
	add("storage", storageOrder, "get", "update", "delete", "claim", "update_lifecycle", "begin", "end", "create")
	add("storage", globalOrder, "list", "check_cycle", "batch_update", "begin_release_code_review", "complete_release_code_review", "increment_tasks_completed", "ping")
	// The legacy project-store cutover backs up, publishes and archives whole
	// databases, and its inspect probe gates every canonical storage call, so
	// it serializes against every other request.
	add("storage", globalOrder, "legacy_store_migration")
	return orders
}()

// ValidateOrdering checks a concrete composition against the explicit table.
// The runtime fallback for unknown methods cannot satisfy this check.
func ValidateOrdering(r *Registry) error {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var missing []string
	for id := range r.handlers {
		if requestOrders[id] == nil {
			missing = append(missing, id.Component+"."+id.Method)
		}
	}
	if len(missing) != 0 {
		slices.Sort(missing)
		return fmt.Errorf("plugin methods without ordering classification: %s", strings.Join(missing, ", "))
	}
	return nil
}

func (s *Server) requestOrder(req transport.Request) requestOrder {
	extract := requestOrders[key(req.Component, req.Method)]
	if extract == nil {
		return globalOrder(req)
	}
	if registry, ok := s.dispatcher.(*Registry); ok && (req.Component != "plugin" || req.Method != transport.MethodPing) {
		if !registry.hasMethods(req.Component, []string{req.Method}) {
			return globalOrder(req)
		}
	}
	return extract(req)
}

type orderFields struct {
	fields map[string]json.RawMessage
	valid  *bool
}

func parseOrderFields(raw json.RawMessage, markers ...string) orderFields {
	valid := true
	return orderFields{valid: &valid}.object(raw, markers...)
}

func (p orderFields) object(raw json.RawMessage, markers ...string) orderFields {
	fields, err := jsonstrict.Object(raw, markers, jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes), jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth))
	if err != nil {
		*p.valid = false
	}
	return orderFields{fields: fields, valid: p.valid}
}

func (p orderFields) nested(name string, fields ...string) orderFields {
	return p.object(p.fields[name], fields...)
}

func (p orderFields) text(name string) string {
	value, ok := p.fields[name]
	if !ok {
		return ""
	}
	var text *string
	if err := json.Unmarshal(value, &text); err != nil || text == nil {
		*p.valid = false
		return ""
	}
	return *text
}

func makeOrder(p orderFields, keys ...orderingKey) requestOrder {
	if !*p.valid || slices.Contains(keys, orderingKey{}) {
		return requestOrder{global: true}
	}
	unique := keys[:0]
	for _, key := range keys {
		if !slices.Contains(unique, key) {
			unique = append(unique, key)
		}
	}
	return requestOrder{keys: unique}
}

func (p orderFields) key(domain string, fields ...string) orderingKey {
	var values [3]string
	for i, field := range fields {
		values[i] = p.text(field)
		if strings.TrimSpace(values[i]) == "" {
			return orderingKey{}
		}
	}
	return orderingKey{domain, values[0], values[1], values[2]}
}

func fixedKey(domain string) orderExtractor {
	return func(transport.Request) requestOrder {
		return requestOrder{keys: []orderingKey{{domain: domain}}}
	}
}

func byKey(domain string, fields ...string) orderExtractor {
	return func(req transport.Request) requestOrder {
		p := parseOrderFields(req.Params, fields...)
		return makeOrder(p, p.key(domain, fields...))
	}
}

func byNested(path, domain string, fields ...string) orderExtractor {
	return func(req transport.Request) requestOrder {
		p := parseOrderFields(req.Params, path).nested(path, fields...)
		return makeOrder(p, p.key(domain, fields...))
	}
}

func taskOrder(req transport.Request) requestOrder {
	p := parseOrderFields(req.Params, "task_id", "id")
	task, alias := p.text("task_id"), p.text("id")
	if task != "" && alias != "" && task != alias {
		return globalOrder(req)
	}
	if task == "" {
		task = alias
	}
	if strings.TrimSpace(task) == "" {
		return globalOrder(req)
	}
	return makeOrder(p, orderingKey{domain: "task", first: task})
}

func taskDependencyOrder(req transport.Request) requestOrder {
	p := parseOrderFields(req.Params, "task_id", "depends_on_task_id")
	return makeOrder(p, p.key("task", "task_id"), p.key("task", "depends_on_task_id"))
}

func schedulerLeaseOrder(req transport.Request) requestOrder {
	p := parseOrderFields(req.Params, "version", "provider_namespace", "repo_root", "reservation_id")
	var version int
	if err := json.Unmarshal(p.fields["version"], &version); err != nil || version != 2 {
		return globalOrder(req)
	}
	return makeOrder(p, p.key("scheduler_reservation", "provider_namespace", "repo_root", "reservation_id"))
}

func submissionKeys(p orderFields, name string) []orderingKey {
	binding := p.nested(name, "authority_id", "scope", "admission_key", "preparation_id")
	keys := []orderingKey{binding.key("dispatch", "authority_id", "scope", "admission_key")}
	if preparation := binding.text("preparation_id"); preparation != "" {
		keys = append(keys, binding.key("preparation", "preparation_id"))
	}
	return keys
}

func dispatchOrder(name string) orderExtractor {
	return func(req transport.Request) requestOrder {
		p := parseOrderFields(req.Params, name)
		return makeOrder(p, submissionKeys(p, name)...)
	}
}

func schedulerTransferOrder(req transport.Request) requestOrder {
	p := parseOrderFields(req.Params, "source", "target")
	source := p.nested("source", "provider_namespace", "acquisition_id").key("scheduler", "provider_namespace", "acquisition_id")
	target := p.nested("target", "binding")
	return makeOrder(p, append(submissionKeys(target, "binding"), source)...)
}

func schedulerCancelOrder(req transport.Request) requestOrder {
	p := parseOrderFields(req.Params, "source", "target")
	if p.fields["source"] != nil && p.fields["target"] == nil {
		source := p.nested("source", "provider_namespace", "acquisition_id")
		return makeOrder(p, source.key("scheduler", "provider_namespace", "acquisition_id"))
	}
	if p.fields["target"] != nil && p.fields["source"] == nil {
		return makeOrder(p, submissionKeys(p.nested("target", "binding"), "binding")...)
	}
	return globalOrder(req)
}

func adhocOrder(req transport.Request) requestOrder {
	p := parseOrderFields(req.Params, "reference", "operation")
	claims := p.nested("reference", "claims").nested("claims", "execution_id")
	execution := claims.key("adhoc", "execution_id")
	if req.Method != "task_adhoc_cancel" {
		operation := p.nested("operation", "execution_id")
		if execution != operation.key("adhoc", "execution_id") {
			return globalOrder(req)
		}
	}
	return makeOrder(p, execution)
}

func storageOrder(req transport.Request) requestOrder {
	p := parseOrderFields(req.Params, "entity", "id", "body")
	entity := p.text("entity")
	switch req.Method {
	case "get", "update", "delete", "claim", "update_lifecycle":
		if entity == "tasks" {
			return makeOrder(p, p.key("task", "id"))
		}
		if entity == "work_sessions" && req.Method == "get" {
			return makeOrder(p, p.key("session", "id"))
		}
	case "begin":
		if entity == "work_sessions" {
			return makeOrder(p, p.nested("body", "task_id").key("task", "task_id"))
		}
	case "end":
		if entity == "work_sessions" {
			return makeOrder(p, p.key("session", "id"))
		}
	case "create":
		switch entity {
		case "task_progress", "work_logs", "status_transitions":
			return makeOrder(p, p.nested("body", "task_id").key("task", "task_id"))
		}
	}
	return globalOrder(req)
}

// All unknown or ambiguous invocations keep tools.handle's global barrier.
// Direct and generic calls use the same argument classifier.
func decisionToolOrder(req transport.Request) requestOrder {
	var envelope struct {
		Tool      string          `json:"tool"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if req.Component == "decisions" || req.Component == "tasks" {
		var err error
		envelope.Tool = req.Component
		envelope.Arguments, err = injectAction(req.Method, req.Params)
		if err != nil {
			return globalOrder(req)
		}
	} else if jsonstrict.Decode(req.Params, &envelope) != nil {
		return globalOrder(req)
	}
	if envelope.Tool == "tasks" {
		var alias struct {
			Action     string `json:"action"`
			ID         string `json:"id"`
			Escalation string `json:"escalation_id"`
			Answer     string `json:"answer"`
		}
		if jsonstrict.Decode(envelope.Arguments, &alias) == nil && alias.Action == "resolve_escalation" && strings.TrimSpace(alias.ID+alias.Escalation) != "" && strings.TrimSpace(alias.Answer) != "" {
			return requestOrder{global: true, settlement: true}
		}
		return globalOrder(req)
	}
	if envelope.Tool != "decisions" {
		return globalOrder(req)
	}
	var call struct {
		Action  string          `json:"action"`
		ID      string          `json:"request_id"`
		Version json.RawMessage `json:"contract_version"`
		Timeout json.RawMessage `json:"timeout_seconds"`
		Option  json.RawMessage `json:"option"`
		Role    json.RawMessage `json:"decided_by"`
		Note    json.RawMessage `json:"note"`
	}
	if jsonstrict.Decode(envelope.Arguments, &call) != nil || strings.TrimSpace(call.ID) == "" || call.Version != nil && string(call.Version) != "1" {
		return globalOrder(req)
	}
	if call.Action == "await" && call.Option == nil && call.Role == nil && call.Note == nil {
		var seconds *int
		if call.Timeout != nil && (json.Unmarshal(call.Timeout, &seconds) != nil || seconds == nil || *seconds < 0 || *seconds > 20) {
			return globalOrder(req)
		}
		return requestOrder{observer: true}
	}
	var note, option, role string
	if call.Timeout != nil || call.Note != nil && (string(call.Note) == "null" || json.Unmarshal(call.Note, &note) != nil) {
		return globalOrder(req)
	}
	if call.Action == "cancel" && call.Option == nil && call.Role == nil ||
		call.Action == "answer" && json.Unmarshal(call.Role, &role) == nil && role == "human" && json.Unmarshal(call.Option, &option) == nil && strings.TrimSpace(option) != "" {
		return requestOrder{global: true, settlement: true}
	}
	return globalOrder(req)
}
