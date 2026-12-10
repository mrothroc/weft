# Storage Spec: Audit and Workflow Entities

Status transitions, progress, work logs, quests, strands, and quest journal. All derived from `internal/model/` and `internal/storage/store.go`.

## Status Transitions

**Immutable** audit log of task status changes. Create and List only.

### Entity (StatusTransition)

| Field | Type | JSON | Notes |
|-------|------|------|-------|
| ID | string | `id` | Server-generated |
| TaskID | string | `task_id` | |
| FromStatus | string | `from_status` | Previous status |
| ToStatus | string | `to_status` | New status |
| ChangedBy | string | `changed_by` | Agent or "system" |
| ChangedAt | datetime | `changed_at` | Server-generated |
| Reason | string | `reason` | Optional explanation |

### CreateStatusTransition

| Field | Type | JSON | Required |
|-------|------|------|----------|
| TaskID | string | `task_id` | Yes |
| FromStatus | string | `from_status` | Yes |
| ToStatus | string | `to_status` | Yes |
| ChangedBy | string | `changed_by` | Yes |
| Reason | string | `reason` | No |

### StatusLogFilter

| Field | Type | JSON |
|-------|------|------|
| TaskID | string | `task_id` |
| Limit | int | `limit` |
| Offset | int | `offset` |

---

## Task Progress

**Append-only** progress updates. Create and List only.

### Entity (TaskProgress)

| Field | Type | JSON |
|-------|------|------|
| ID | string | `id` |
| TaskID | string | `task_id` |
| Percentage | int | `percentage` | 0-100 |
| Notes | string | `notes` |
| LoggedAt | datetime | `logged_at` |

### CreateTaskProgress

| Field | Type | JSON | Required |
|-------|------|------|----------|
| TaskID | string | `task_id` | Yes |
| Percentage | int | `percentage` | Yes |
| Notes | string | `notes` | No |

### TaskProgressFilter

| Field | Type | JSON |
|-------|------|------|
| TaskID | string | `task_id` |
| Limit | int | `limit` |
| Offset | int | `offset` |

---

## Work Logs

**Append-only** work event log. Create and List only.

### Entity (WorkLog)

| Field | Type | JSON |
|-------|------|------|
| ID | string | `id` |
| TaskID | string | `task_id` |
| AgentName | string | `agent_name` |
| EventType | string | `event_type` |
| Summary | string | `summary` |
| CreatedAt | datetime | `created_at` |

### Event Types

Task lifecycle: `claim`, `progress`, `complete`, `release`

Quest-related: `quest_new`, `quest_side`, `quest_done`, `quest_switch`, `quest_lobby`

### CreateWorkLog

| Field | Type | JSON | Required |
|-------|------|------|----------|
| TaskID | string | `task_id` | Yes |
| AgentName | string | `agent_name` | Yes |
| EventType | string | `event_type` | Yes |
| Summary | string | `summary` | No |

### WorkLogFilter

| Field | Type | JSON |
|-------|------|------|
| TaskID | string | `task_id` |
| AgentName | string | `agent_name` |
| Limit | int | `limit` |
| Offset | int | `offset` |

---

## Quests

Cognitive focus units within a workstream. Full CRUD.

### Entity (Quest)

| Field | Type | JSON | Notes |
|-------|------|------|-------|
| ID | string | `id` | |
| Workstream | string | `workstream` | |
| Name | string | `name` | |
| Description | string | `description` | |
| Status | QuestStatus | `status` | See enum below |
| TokenBudget | int | `token_budget` | |
| TokensUsed | int | `tokens_used` | |
| ParentQuestID | *string | `parent_quest_id` | Nullable |
| StackPosition | *int | `stack_position` | Nullable, LIFO ordering |
| Summary | string | `summary` | |
| StowedAt | *datetime | `stowed_at` | Nullable |
| ArchivedAt | *datetime | `archived_at` | Nullable |
| CreatedAt | datetime | `created_at` | |
| UpdatedAt | datetime | `updated_at` | |
| CompletedAt | *datetime | `completed_at` | Nullable |

### QuestStatus Enum

`active`, `completed`, `archived`, `stowed`, `suspended`, `cooling`

### Quest/Strand LIFO Relationship

Quests operate as a LIFO stack within a workstream:
- `StackPosition` indicates depth (1 = top of stack)
- Side quests push onto the stack (higher position)
- Completing or switching pops back to the parent
- `ParentQuestID` links child → parent in the stack

### CreateQuest

| Field | Type | JSON | Required |
|-------|------|------|----------|
| Workstream | string | `workstream` | Yes |
| Name | string | `name` | Yes |
| Description | string | `description` | No |
| TokenBudget | int | `token_budget` | No |
| ParentQuestID | string | `parent_quest_id` | No |
| StackPosition | *int | `stack_position` | No |

### UpdateQuest

All optional. Double pointers for nullable fields.

| Field | Type | JSON |
|-------|------|------|
| Name | *string | `name` |
| Description | *string | `description` |
| Status | *QuestStatus | `status` |
| TokenBudget | *int | `token_budget` |
| TokensUsed | *int | `tokens_used` |
| ParentQuestID | **string | `parent_quest_id` |
| StackPosition | **int | `stack_position` |
| Summary | *string | `summary` |
| StowedAt | **datetime | `stowed_at` |
| ArchivedAt | **datetime | `archived_at` |
| CompletedAt | **datetime | `completed_at` |

### QuestFilter

| Field | Type | JSON |
|-------|------|------|
| Workstream | string | `workstream` |
| Status | QuestStatus | `status` |
| UpdatedBefore | *datetime | `updated_before` |
| Limit | int | `limit` |
| Offset | int | `offset` |

---

## Strands

Lines of work within a quest. Full CRUD.

### Entity (Strand)

| Field | Type | JSON |
|-------|------|------|
| ID | string | `id` |
| QuestID | string | `quest_id` |
| Name | string | `name` |
| Description | string | `description` |
| Status | StrandStatus | `status` |
| TokenBudget | int | `token_budget` |
| TokensUsed | int | `tokens_used` |
| ParentStrandID | *string | `parent_strand_id` |
| CreatedAt | datetime | `created_at` |
| UpdatedAt | datetime | `updated_at` |
| CompletedAt | *datetime | `completed_at` |
| ArchivedAt | *datetime | `archived_at` |

### StrandStatus Enum

`active`, `completed`, `archived`, `cooling`

### CreateStrand

| Field | Type | JSON | Required |
|-------|------|------|----------|
| QuestID | string | `quest_id` | Yes |
| Name | string | `name` | Yes |
| Description | string | `description` | No |
| ParentStrandID | string | `parent_strand_id` | No |

### UpdateStrand

| Field | Type | JSON |
|-------|------|------|
| Name | *string | `name` |
| Description | *string | `description` |
| Status | *StrandStatus | `status` |
| TokenBudget | *int | `token_budget` |
| TokensUsed | *int | `tokens_used` |
| ParentStrandID | **string | `parent_strand_id` |
| CompletedAt | **datetime | `completed_at` |
| ArchivedAt | **datetime | `archived_at` |

### StrandFilter

| Field | Type | JSON |
|-------|------|------|
| QuestID | string | `quest_id` |
| Status | StrandStatus | `status` |
| Limit | int | `limit` |
| Offset | int | `offset` |

---

## Quest Journal

**Immutable** event log for quests. Create and List only.

### Entity (QuestJournalEntry)

| Field | Type | JSON |
|-------|------|------|
| ID | string | `id` |
| QuestID | string | `quest_id` |
| StrandID | string | `strand_id` | Optional |
| EventType | string | `event_type` |
| PayloadJSON | string | `payload_json` |
| CreatedAt | datetime | `created_at` |

### Event Types

Quest lifecycle: `quest_new`, `quest_side`, `quest_done`, `quest_switch`, `quest_lobby`

Decay: `decay_cooling`, `decay_archived`

Probes: `probe_emitted`, `probe_response`

### CreateQuestJournalEntry

| Field | Type | JSON | Required |
|-------|------|------|----------|
| QuestID | string | `quest_id` | Yes |
| StrandID | string | `strand_id` | No |
| EventType | string | `event_type` | Yes |
| PayloadJSON | string | `payload_json` | Yes |

### QuestJournalFilter

| Field | Type | JSON |
|-------|------|------|
| QuestID | string | `quest_id` |
| EventType | string | `event_type` |
| Limit | int | `limit` |
| Offset | int | `offset` |
