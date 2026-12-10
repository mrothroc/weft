# Gate Escalation Protocol

When a gate cannot reach a definitive verdict, it can escalate to a human decision-maker. This document defines the escalation lifecycle.

## Overview

```
Gate evaluates artifact
  |
  +-- verdict: "accept" --> workflow continues
  +-- verdict: "reject" --> workflow returns to previous state
  +-- verdict: "escalate" --> workflow PAUSES
        |
        +-- EscalationRequest surfaces to human
        +-- Human provides EscalationResponse
        +-- Workflow RESUMES with the answer
```

## Escalation Request

When a gate returns `verdict: "escalate"`, it includes an `EscalationRequest`:

```json
{
  "verdict": "escalate",
  "escalation": {
    "question": "Should this task require a design document given its complexity?",
    "options": [
      {
        "id": "yes_design",
        "label": "Yes, require design",
        "description": "Task will move to needs_design status"
      },
      {
        "id": "no_design",
        "label": "No, proceed without design",
        "description": "Task will move to ready_for_implementation"
      },
      {
        "id": "defer",
        "label": "Defer decision",
        "description": "Keep task in current state, re-evaluate later"
      }
    ],
    "context": {
      "task_id": "12345",
      "gate_name": "design_coverage",
      "findings": [],
      "confidence": 0.45
    },
    "timeout": "72h"
  }
}
```

### EscalationRequest Schema

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `question` | string | yes | Human-readable question requiring a decision |
| `options` | EscalationOption[] | yes | Available choices (at least 2) |
| `context` | object | no | Additional context for the decision-maker |
| `timeout` | string | no | Duration after which escalation auto-resolves (e.g., "72h") |

### EscalationOption Schema

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `id` | string | yes | Machine-readable option identifier |
| `label` | string | yes | Short human-readable label |
| `description` | string | no | Longer explanation of the option |

## Workflow Pause

When the workflow receives an escalation verdict:

1. The task enters `waiting_for_human` state
2. The escalation is persisted (survives restarts)
3. The escalation surfaces to the human via the appropriate channel

## Surfacing Escalations

An escalation surfaces in the MCP tool response when the task is queried
(and in `tasks action=list_escalations`); a human answers with
`tasks action=resolve_escalation`. A provider with its own UI may surface it
there as well; the MCP actions are what the bundled weft-local plugin serves.

### MCP Surfacing

When a user queries a task that has a pending escalation:

```json
{
  "task_id": "12345",
  "status": "waiting_for_human",
  "pending_escalation": {
    "question": "Should this task require a design document?",
    "options": [...],
    "escalated_at": "2026-03-06T12:00:00Z",
    "gate_name": "design_coverage"
  }
}
```

## Escalation Response

The human resolves the escalation by providing an `EscalationResponse`:

```json
{
  "chosen_option": "yes_design",
  "rationale": "Task involves cross-service API changes, needs architectural review"
}
```

### EscalationResponse Schema

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `chosen_option` | string | yes | ID of the selected option (must match an option from the request) |
| `rationale` | string | no | Human explanation for the choice |

## Workflow Resume

After the human responds:

1. The escalation response is recorded in the knowledge base (becomes a deterministic constraint for future similar decisions)
2. The workflow resumes: the gate's effect corresponding to the chosen option is applied
3. The task exits `waiting_for_human` state

## Knowledge Base Integration

Human escalation responses become KG process decisions:

```
knowledge action=decision
  project_id="..."
  title="Design required for cross-service API tasks"
  rationale="Task involves cross-service API changes, needs architectural review"
```

This closes the loop: future similar escalations can be auto-resolved by matching against existing KG decisions, converting what was an ESCALATE into an AUTO_FIX.

## Timeout Handling

If `timeout` is specified and expires without a human response:

1. The escalation auto-resolves using the **first option** (default)
2. A journal entry records the timeout
3. The workflow resumes

Implementers may configure a different default option or keep the escalation pending indefinitely (no timeout).
