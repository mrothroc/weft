package fixture

import _ "embed"

// DeliveryProcessName is the process name declared inside
// widget-delivery.yaml. Tests that register the fixture process with a
// resolver or provider map should key it under this name.
const DeliveryProcessName = "widget-delivery"

// DeliveryProcessYAML is a neutral, multi-stage process definition used by
// host tests that need a realistic workflow topology (draft stage with its
// own gate, work stage with multiple bound gates, escalation states, a
// human-wait state, terminal success/failure states, and gate-escalation
// rules) without importing any plugin-owned workflow.
//
// Topology summary:
//
//	todo -> claimed -> assembling -> checked -> reviewing -> completed
//	todo -> needs_draft -> draft_ready -> ready_for_assembly -> ...
//
// Gates: draft_review (auto, on draft_ready->ready_for_assembly);
// final_check + intake_check + quality_review (manual, on
// assembling->checked). Escalation rules: quality_review escalates after 3
// attempts to an engine with the "debugging" strength; draft_review after 2
// attempts to "broad-context".
//
//go:embed widget-delivery.yaml
var DeliveryProcessYAML []byte
