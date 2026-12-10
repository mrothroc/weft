// Package storage is a pure type-alias proxy over the plugin's internal storage
// interfaces (plugins/weft-local/internal/storage). It exists so packages
// outside the plugin's internal/ tree can name the plugin store interfaces and
// filter types by stable public paths. It defines no aggregate interfaces of
// its own — callers that need a subset of the store define their own narrow
// port; callers that need the whole store use Store.
package storage

import (
	pluginstorage "wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type Store = pluginstorage.Store
type SchedulerLifecycleStore = pluginstorage.SchedulerLifecycleStore
type UnsupportedCapabilityError = pluginstorage.UnsupportedCapabilityError
type ProjectStore = pluginstorage.ProjectStore
type ProjectFilter = pluginstorage.ProjectFilter
type ReleaseStore = pluginstorage.ReleaseStore
type ReleaseFilter = pluginstorage.ReleaseFilter
type EpicStore = pluginstorage.EpicStore
type EpicFilter = pluginstorage.EpicFilter
type JourneyStore = pluginstorage.JourneyStore
type JourneyFilter = pluginstorage.JourneyFilter
type TaskStore = pluginstorage.TaskStore
type TaskLifecycleUpdate = pluginstorage.TaskLifecycleUpdate
type TaskLifecycleAudit = pluginstorage.TaskLifecycleAudit
type AuditedTaskLifecycleUpdate = pluginstorage.AuditedTaskLifecycleUpdate
type AuditedTaskLifecycleStore = pluginstorage.AuditedTaskLifecycleStore
type TaskLifecycleStore = pluginstorage.TaskLifecycleStore
type TaskBulkLifecycleStore = pluginstorage.TaskBulkLifecycleStore
type BulkTaskLifecyclePatch = pluginstorage.BulkTaskLifecyclePatch
type TaskLifecycleMalformedStore = pluginstorage.TaskLifecycleMalformedStore
type TaskFilter = pluginstorage.TaskFilter
type DesignStore = pluginstorage.DesignStore
type DesignFilter = pluginstorage.DesignFilter
type TaskDependencyStore = pluginstorage.TaskDependencyStore
type TaskDependencyFilter = pluginstorage.TaskDependencyFilter
type ReleaseDependencyStore = pluginstorage.ReleaseDependencyStore
type ReleaseDependencyFilter = pluginstorage.ReleaseDependencyFilter
type ReviewResultStore = pluginstorage.ReviewResultStore
type ReviewResultFilter = pluginstorage.ReviewResultFilter
type StatusLogStore = pluginstorage.StatusLogStore
type StatusLogFilter = pluginstorage.StatusLogFilter
type AgentStore = pluginstorage.AgentStore
type TaskProgressStore = pluginstorage.TaskProgressStore
type TaskProgressFilter = pluginstorage.TaskProgressFilter
type WorkLogStore = pluginstorage.WorkLogStore
type WorkLogFilter = pluginstorage.WorkLogFilter
type DecisionStore = pluginstorage.DecisionStore
type DecisionSupersessionStore = pluginstorage.DecisionSupersessionStore
type DecisionFilter = pluginstorage.DecisionFilter
type DecisionSearchFilter = pluginstorage.DecisionSearchFilter
type KnowledgeStore = pluginstorage.KnowledgeStore
type KnowledgeRelFilter = pluginstorage.KnowledgeRelFilter
type HistoryFilter = pluginstorage.HistoryFilter
type WorkSessionStore = pluginstorage.WorkSessionStore
type WorkSessionFilter = pluginstorage.WorkSessionFilter
type TimedOutClaimStore = pluginstorage.TimedOutClaimStore
type EntityStore = pluginstorage.EntityStore
type EntityFilter = pluginstorage.EntityFilter
