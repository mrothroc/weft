// Package model — knowledge types (public proxy, see task.go).

package model

import (
	internalmodel "wefthq.dev/weft/plugins/weft-local/internal/model"
)

type Decision = internalmodel.Decision
type CreateDecision = internalmodel.CreateDecision
type KnowledgeRelationship = internalmodel.KnowledgeRelationship
type CreateRelationship = internalmodel.CreateRelationship
type SearchResult = internalmodel.SearchResult
type SearchItem = internalmodel.SearchItem
type ContextResult = internalmodel.ContextResult
type ContextItem = internalmodel.ContextItem
type HistoryEntry = internalmodel.HistoryEntry

const (
	RelationTypeSupersedes    = internalmodel.RelationTypeSupersedes
	RelationTypeConflictsWith = internalmodel.RelationTypeConflictsWith
	RelationTypeInfluences    = internalmodel.RelationTypeInfluences
	RelationTypeParentChild   = internalmodel.RelationTypeParentChild
	RelationTypeRelated       = internalmodel.RelationTypeRelated

	DecisionTypeArchitectural = internalmodel.DecisionTypeArchitectural
	DecisionTypeFeature       = internalmodel.DecisionTypeFeature
	DecisionTypeTechnical     = internalmodel.DecisionTypeTechnical
	DecisionTypeProcess       = internalmodel.DecisionTypeProcess
	DecisionTypeStrategic     = internalmodel.DecisionTypeStrategic

	DecidedByHuman = internalmodel.DecidedByHuman
	DecidedByAgent = internalmodel.DecidedByAgent

	DecisionStatusProposed    = internalmodel.DecisionStatusProposed
	DecisionStatusApproved    = internalmodel.DecisionStatusApproved
	DecisionStatusImplemented = internalmodel.DecisionStatusImplemented
	DecisionStatusRejected    = internalmodel.DecisionStatusRejected
	DecisionStatusSuperseded  = internalmodel.DecisionStatusSuperseded
)

var ValidDecidedBy = internalmodel.ValidDecidedBy
var ValidDecisionType = internalmodel.ValidDecisionType
var ValidDecisionStatus = internalmodel.ValidDecisionStatus
var ValidRelationType = internalmodel.ValidRelationType
var AllDecisionStatuses = internalmodel.AllDecisionStatuses
var AllRelationTypes = internalmodel.AllRelationTypes
