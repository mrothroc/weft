# Storage Spec: Core Entities

JSON schemas for the 5 core entity types. All fields derived from `internal/model/`.

## Projects

### Entity

| Field | Type | JSON | Notes |
|-------|------|------|-------|
| ID | string | `id` | Server-generated |
| Name | string | `name` | |
| Description | string | `description` | |
| Status | string | `status` | Defaults to "active" |
| CreatedAt | datetime | `created_at` | Server-generated |
| UpdatedAt | datetime | `updated_at` | Server-managed |

### CreateProject

| Field | Type | JSON | Required |
|-------|------|------|----------|
| Name | string | `name` | Yes |
| Description | string | `description` | No |
| Status | string | `status` | No (default: "active") |
| Priority | string | `priority` | No (default: "5") |

### UpdateProject

All fields optional (nil = don't change):

| Field | Type | JSON |
|-------|------|------|
| Name | *string | `name` |
| Description | *string | `description` |
| Status | *string | `status` |

### ProjectFilter

| Field | Type | JSON | Description |
|-------|------|------|-------------|
| Status | string | `status` | Filter by status |
| Limit | int | `limit` | Max results |
| Offset | int | `offset` | Pagination offset |

---

## Releases

### Entity

| Field | Type | JSON | Notes |
|-------|------|------|-------|
| ID | string | `id` | Server-generated |
| ProjectID | string | `project_id` | |
| Name | string | `name` | |
| Description | string | `description` | |
| Status | string | `status` | planned, in_progress, deployed, cancelled, archived |
| CreatedAt | datetime | `created_at` | |
| UpdatedAt | datetime | `updated_at` | |

### CreateRelease

| Field | Type | JSON | Required |
|-------|------|------|----------|
| ProjectID | string | `project_id` | Yes |
| Name | string | `name` | Yes |
| Description | string | `description` | No |
| Status | string | `status` | No |

### UpdateRelease

| Field | Type | JSON |
|-------|------|------|
| Name | *string | `name` |
| Description | *string | `description` |
| Status | *string | `status` |

### ReleaseFilter

| Field | Type | JSON | Description |
|-------|------|------|-------------|
| ProjectID | string | `project_id` | Filter by project |
| Status | string | `status` | Filter by status |
| IncludeArchived | bool | `include_archived` | Include archived (default: false) |
| Limit | int | `limit` | |
| Offset | int | `offset` | |

---

## Epics

### Entity

| Field | Type | JSON | Notes |
|-------|------|------|-------|
| ID | string | `id` | |
| ProjectID | string | `project_id` | |
| Name | string | `name` | |
| Description | string | `description` | |
| Status | string | `status` | |
| Priority | int | `priority` | |
| DueDate | *datetime | `due_date` | Nullable |
| AcceptanceCriteria | string | `acceptance_criteria` | |
| CreatedAt | datetime | `created_at` | |
| UpdatedAt | datetime | `updated_at` | |

### CreateEpic

| Field | Type | JSON | Required |
|-------|------|------|----------|
| ProjectID | string | `project_id` | Yes |
| Name | string | `name` | Yes |
| Description | string | `description` | No |
| Priority | int | `priority` | No |
| DueDate | *datetime | `due_date` | No |
| AcceptanceCriteria | string | `acceptance_criteria` | No |

### UpdateEpic

| Field | Type | JSON |
|-------|------|------|
| Name | *string | `name` |
| Description | *string | `description` |
| Status | *string | `status` |
| AcceptanceCriteria | *string | `acceptance_criteria` |
| Priority | *int | `priority` |
| DueDate | **datetime | `due_date` | Double pointer: nil=don't change, non-nil→nil=clear, non-nil→value=set |

### EpicFilter

| Field | Type | JSON |
|-------|------|------|
| ProjectID | string | `project_id` |
| Status | string | `status` |
| Limit | int | `limit` |
| Offset | int | `offset` |

---

## Journeys

### Entity

| Field | Type | JSON | Notes |
|-------|------|------|-------|
| ID | string | `id` | |
| EpicID | string | `epic_id` | Empty = no epic |
| Name | string | `name` | |
| Description | string | `description` | |
| Status | string | `status` | |
| Priority | int | `priority` | |
| DueDate | *datetime | `due_date` | Nullable |
| CreatedAt | datetime | `created_at` | |
| UpdatedAt | datetime | `updated_at` | |

### CreateJourney

| Field | Type | JSON | Required |
|-------|------|------|----------|
| EpicID | string | `epic_id` | No |
| Name | string | `name` | Yes |
| Description | string | `description` | No |
| Priority | int | `priority` | No |
| DueDate | *datetime | `due_date` | No |

### UpdateJourney

| Field | Type | JSON |
|-------|------|------|
| EpicID | *string | `epic_id` |
| Name | *string | `name` |
| Description | *string | `description` |
| Status | *string | `status` |
| Priority | *int | `priority` |
| DueDate | **datetime | `due_date` |

### JourneyFilter

| Field | Type | JSON |
|-------|------|------|
| EpicID | string | `epic_id` |
| Status | string | `status` |
| Limit | int | `limit` |
| Offset | int | `offset` |

---

## Tasks

### Entity

| Field | Type | JSON | Notes |
|-------|------|------|-------|
| ID | string | `id` | |
| ProjectID | string | `project_id` | |
| EpicID | string | `epic_id` | Empty = no epic |
| JourneyID | string | `journey_id` | Empty = no journey |
| ReleaseID | string | `release_id` | Empty = no release |
| Title | string | `name` | JSON key is `name` |
| Description | string | `description` | |
| AcceptanceCriteria | string | `acceptance_criteria` | |
| Status | TaskStatus | `status` | See status enum below |
| Priority | string | `priority` | |
| AssignedTo | string | `assigned_to` | |
| ClaimedBy | string | `claimed_by` | Agent ID |
| ClaimedAt | *datetime | `claimed_at` | Nullable |
| CreatedAt | datetime | `created_at` | |
| UpdatedAt | datetime | `updated_at` | |
| CompletedAt | *datetime | `completed_at` | Nullable |

### TaskStatus Enum

`todo`, `claimed`, `in_progress`, `completed`, `cancelled`, `blocked`, `needs_design`, `design_ready`, `ready_for_implementation`

### CreateTask

| Field | Type | JSON | Required |
|-------|------|------|----------|
| ProjectID | string | `project_id` | Yes |
| EpicID | string | `epic_id` | No (auto from journey) |
| JourneyID | string | `journey_id` | No |
| ReleaseID | string | `release_id` | No |
| Title | string | `name` | Yes |
| Description | string | `description` | No |
| AcceptanceCriteria | string | `acceptance_criteria` | No |
| Priority | string | `priority` | No |
| AssignedTo | string | `assigned_to` | No |
| NeedsDesign | bool | `needs_design` | No (if true, status starts as needs_design) |

### UpdateTask

All optional. Double pointers for ClaimedAt/CompletedAt.

| Field | Type | JSON |
|-------|------|------|
| Title | *string | `name` |
| Description | *string | `description` |
| AcceptanceCriteria | *string | `acceptance_criteria` |
| Status | *TaskStatus | `status` |
| Priority | *string | `priority` |
| AssignedTo | *string | `assigned_to` |
| ClaimedBy | *string | `claimed_by` |
| ReleaseID | *string | `release_id` |
| ClaimedAt | **datetime | `claimed_at` |
| CompletedAt | **datetime | `completed_at` |

Audit metadata (not persisted): `ChangedBy`, `ChangeReason` — used by service layer for status transition audit log.

### TaskFilter

| Field | Type | JSON |
|-------|------|------|
| ProjectID | string | `project_id` |
| EpicID | string | `epic_id` |
| JourneyID | string | `journey_id` |
| ReleaseID | string | `release_id` |
| Status | TaskStatus | `status` |
| Priority | string | `priority` |
| AssignedTo | string | `assigned_to` |
| Limit | int | `limit` |
| Offset | int | `offset` |

### BatchUpdateTasks

**Filter** (at least one field required):

| Field | Type | JSON |
|-------|------|------|
| ReleaseID | string | `release_id` |
| Status | TaskStatus | `status` |
| ProjectID | string | `project_id` |

**Update** (at least one field required):

| Field | Type | JSON |
|-------|------|------|
| ReleaseID | *string | `release_id` |
| Status | *TaskStatus | `status` |
| Priority | *string | `priority` |
| AssignedTo | *string | `assigned_to` |

Returns: count of updated rows.
