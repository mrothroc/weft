package model_test

import (
	"reflect"
	"testing"

	weftlocalmodel "wefthq.dev/weft/plugins/weft-local/model"
)

// TestCrossModeParity_Task_TypeIdentityPreserved asserts that the public
// proxy's Task and TaskDependency types retain the canonical field contract.
func TestCrossModeParity_Task_TypeIdentityPreserved(t *testing.T) {
	t.Parallel()

	t.Run("Task", func(t *testing.T) {
		expected := map[string]reflect.Kind{
			"ID":                 reflect.String,
			"ProjectID":          reflect.String,
			"EpicID":             reflect.String,
			"JourneyID":          reflect.String,
			"ReleaseID":          reflect.String,
			"Title":              reflect.String,
			"Description":        reflect.String,
			"AcceptanceCriteria": reflect.String,
			"Status":             reflect.String,
			"Priority":           reflect.String,
			"AssignedTo":         reflect.String,
			"ClaimedBy":          reflect.String,
			"LockedBy":           reflect.String,
			"EstimatedHours":     reflect.Float64,
			"CreatedAt":          reflect.Struct,
			"UpdatedAt":          reflect.Struct,
		}
		assertStructFields(t, reflect.TypeOf(weftlocalmodel.Task{}), expected)
	})

	t.Run("TaskDependency", func(t *testing.T) {
		expected := map[string]reflect.Kind{
			"ID":              reflect.String,
			"TaskID":          reflect.String,
			"DependsOnTaskID": reflect.String,
			"CreatedAt":       reflect.Struct,
		}
		assertStructFields(t, reflect.TypeOf(weftlocalmodel.TaskDependency{}), expected)
	})

	t.Run("UpdateTaskData_pointer_fields_preserved", func(t *testing.T) {
		typ := reflect.TypeOf(weftlocalmodel.UpdateTaskData{})
		pointerFields := []string{
			"Title", "Description", "AcceptanceCriteria",
			"Priority", "AssignedTo", "LockedBy", "ReleaseID",
		}
		for _, name := range pointerFields {
			f, ok := typ.FieldByName(name)
			if !ok {
				t.Errorf("UpdateTaskData missing field %q - OCC contract regressed", name)
				continue
			}
			if f.Type.Kind() != reflect.Pointer {
				t.Errorf("UpdateTaskData.%s kind = %v, want Pointer - flattening pointer fields breaks the nil=no-change OCC contract", name, f.Type.Kind())
			}
		}
		f, ok := typ.FieldByName("EstimatedHours")
		if !ok {
			t.Error("UpdateTaskData missing EstimatedHours")
		} else if f.Type.Kind() != reflect.Pointer || f.Type.Elem().Kind() != reflect.Float64 {
			t.Errorf("UpdateTaskData.EstimatedHours type = %v, want *float64", f.Type)
		}
	})
}

// TestCrossModeParity_Release_TypeIdentityPreserved asserts that the
// public proxy's Release / CreateRelease / UpdateRelease /
// ReleaseDependency types retain the canonical field contract.
func TestCrossModeParity_Release_TypeIdentityPreserved(t *testing.T) {
	t.Parallel()

	t.Run("Release", func(t *testing.T) {
		expected := map[string]reflect.Kind{
			"ID":          reflect.String,
			"ProjectID":   reflect.String,
			"Name":        reflect.String,
			"Description": reflect.String,
			"Status":      reflect.String,
			"Labels":      reflect.Slice,
			"ReviewedAt":  reflect.Pointer,
			"SourceSHA":   reflect.String,
			"CreatedAt":   reflect.Struct,
			"UpdatedAt":   reflect.Struct,
		}
		assertStructFields(t, reflect.TypeOf(weftlocalmodel.Release{}), expected)
	})

	t.Run("CreateRelease", func(t *testing.T) {
		expected := map[string]reflect.Kind{
			"ProjectID":   reflect.String,
			"Name":        reflect.String,
			"Description": reflect.String,
			"Status":      reflect.String,
			"Labels":      reflect.Slice,
		}
		assertStructFields(t, reflect.TypeOf(weftlocalmodel.CreateRelease{}), expected)
	})

	t.Run("UpdateRelease_pointer_fields_preserved", func(t *testing.T) {
		typ := reflect.TypeOf(weftlocalmodel.UpdateRelease{})
		pointerFields := []string{
			"Name", "Description", "Status", "ProjectID", "Labels",
			"ReviewedAt", "SourceSHA",
		}
		for _, name := range pointerFields {
			f, ok := typ.FieldByName(name)
			if !ok {
				t.Errorf("UpdateRelease missing field %q - extraction contract regressed", name)
				continue
			}
			if f.Type.Kind() != reflect.Pointer {
				t.Errorf("UpdateRelease.%s kind = %v, want Pointer - flattening pointer fields breaks the nil=no-change contract", name, f.Type.Kind())
			}
		}
	})

	t.Run("ReleaseDependency", func(t *testing.T) {
		expected := map[string]reflect.Kind{
			"ID":                 reflect.String,
			"ReleaseID":          reflect.String,
			"DependsOnReleaseID": reflect.String,
			"CreatedAt":          reflect.Struct,
		}
		assertStructFields(t, reflect.TypeOf(weftlocalmodel.ReleaseDependency{}), expected)
	})
}

// TestCrossModeParity_Design_TypeIdentityPreserved asserts that the
// public proxy's Design / CreateDesign / UpdateDesign / ReviewResult /
// CreateReviewResult types retain the canonical field contract.
func TestCrossModeParity_Design_TypeIdentityPreserved(t *testing.T) {
	t.Parallel()

	t.Run("Design", func(t *testing.T) {
		expected := map[string]reflect.Kind{
			"ID":         reflect.String,
			"TaskID":     reflect.String,
			"Content":    reflect.String,
			"Status":     reflect.String,
			"ReviewedAt": reflect.Pointer,
			"CreatedAt":  reflect.Struct,
			"UpdatedAt":  reflect.Struct,
		}
		assertStructFields(t, reflect.TypeOf(weftlocalmodel.Design{}), expected)
	})

	t.Run("CreateDesign", func(t *testing.T) {
		expected := map[string]reflect.Kind{
			"TaskID":  reflect.String,
			"Content": reflect.String,
		}
		assertStructFields(t, reflect.TypeOf(weftlocalmodel.CreateDesign{}), expected)
	})

	t.Run("UpdateDesign_pointer_fields_preserved", func(t *testing.T) {
		typ := reflect.TypeOf(weftlocalmodel.UpdateDesign{})
		pointerFields := []string{
			"Content", "Status", "Approver", "ReviewedAt",
			"ExpectedUpdatedAt",
		}
		for _, name := range pointerFields {
			f, ok := typ.FieldByName(name)
			if !ok {
				t.Errorf("UpdateDesign missing field %q - extraction contract regressed", name)
				continue
			}
			if f.Type.Kind() != reflect.Pointer {
				t.Errorf("UpdateDesign.%s kind = %v, want Pointer - flattening pointer fields breaks the nil=no-change OCC contract", name, f.Type.Kind())
			}
		}
	})

	t.Run("ReviewResult", func(t *testing.T) {
		expected := map[string]reflect.Kind{
			"ID":           reflect.String,
			"TaskID":       reflect.String,
			"ReleaseID":    reflect.String,
			"ReviewType":   reflect.String,
			"Verdict":      reflect.String,
			"FindingsJSON": reflect.String,
			"Title":        reflect.String,
			"Content":      reflect.String,
			"Score":        reflect.Float64,
			"AgentName":    reflect.String,
			"SourceSHA":    reflect.String,
			"ReviewedAt":   reflect.Struct,
			"CreatedAt":    reflect.Struct,
		}
		assertStructFields(t, reflect.TypeOf(weftlocalmodel.ReviewResult{}), expected)
	})

	t.Run("CreateReviewResult", func(t *testing.T) {
		expected := map[string]reflect.Kind{
			"TaskID":       reflect.String,
			"ReleaseID":    reflect.String,
			"ReviewType":   reflect.String,
			"Verdict":      reflect.String,
			"FindingsJSON": reflect.String,
			"AgentName":    reflect.String,
			"Title":        reflect.String,
			"Content":      reflect.String,
			"Score":        reflect.Float64,
			"SourceSHA":    reflect.String,
			"Tags":         reflect.String,
		}
		assertStructFields(t, reflect.TypeOf(weftlocalmodel.CreateReviewResult{}), expected)
	})

	t.Run("ReviewVerdict_constants_preserved", func(t *testing.T) {
		cases := map[string]string{
			"ReviewVerdictApproved":      weftlocalmodel.ReviewVerdictApproved,
			"ReviewVerdictNeedsRevision": weftlocalmodel.ReviewVerdictNeedsRevision,
			"ReviewVerdictEscalate":      weftlocalmodel.ReviewVerdictEscalate,
			"ReviewVerdictRejected":      weftlocalmodel.ReviewVerdictRejected,
		}
		want := map[string]string{
			"ReviewVerdictApproved":      "approved",
			"ReviewVerdictNeedsRevision": "needs_revision",
			"ReviewVerdictEscalate":      "escalate",
			"ReviewVerdictRejected":      "rejected",
		}
		for name, got := range cases {
			if got != want[name] {
				t.Errorf("constant %s = %q, want %q - verdict-whitelist alignment regressed", name, got, want[name])
			}
		}
	})
}

// TestCrossModeParity_Epic_TypeIdentityPreserved asserts that the public
// proxy's Epic / CreateEpic / UpdateEpic aliases retain the canonical
// field contract.
func TestCrossModeParity_Epic_TypeIdentityPreserved(t *testing.T) {
	t.Parallel()

	t.Run("Epic", func(t *testing.T) {
		expected := map[string]reflect.Kind{
			"ID":                 reflect.String,
			"ProjectID":          reflect.String,
			"Name":               reflect.String,
			"Description":        reflect.String,
			"Status":             reflect.String,
			"Priority":           reflect.Int,
			"DueDate":            reflect.Pointer,
			"AcceptanceCriteria": reflect.String,
			"CreatedAt":          reflect.Struct,
			"UpdatedAt":          reflect.Struct,
		}
		assertStructFields(t, reflect.TypeOf(weftlocalmodel.Epic{}), expected)
	})

	t.Run("CreateEpic", func(t *testing.T) {
		expected := map[string]reflect.Kind{
			"ProjectID":          reflect.String,
			"Name":               reflect.String,
			"Description":        reflect.String,
			"Priority":           reflect.Int,
			"DueDate":            reflect.Pointer,
			"AcceptanceCriteria": reflect.String,
		}
		assertStructFields(t, reflect.TypeOf(weftlocalmodel.CreateEpic{}), expected)
	})

	t.Run("UpdateEpic_pointer_fields_preserved", func(t *testing.T) {
		typ := reflect.TypeOf(weftlocalmodel.UpdateEpic{})
		pointerFields := []string{
			"Name", "Description", "Status", "AcceptanceCriteria", "Priority", "DueDate",
		}
		for _, name := range pointerFields {
			f, ok := typ.FieldByName(name)
			if !ok {
				t.Errorf("UpdateEpic missing field %q - extraction contract regressed", name)
				continue
			}
			if f.Type.Kind() != reflect.Pointer {
				t.Errorf("UpdateEpic.%s kind = %v, want Pointer - flattening pointer fields breaks the nil=no-change contract", name, f.Type.Kind())
			}
		}
	})
}

// TestCrossModeParity_Journey_TypeIdentityPreserved asserts that the
// public proxy's Journey / CreateJourney / UpdateJourney aliases retain
// the canonical field contract.
func TestCrossModeParity_Journey_TypeIdentityPreserved(t *testing.T) {
	t.Parallel()

	t.Run("Journey", func(t *testing.T) {
		expected := map[string]reflect.Kind{
			"ID":          reflect.String,
			"EpicID":      reflect.String,
			"Name":        reflect.String,
			"Description": reflect.String,
			"Status":      reflect.String,
			"Priority":    reflect.Int,
			"DueDate":     reflect.Pointer,
			"CreatedAt":   reflect.Struct,
			"UpdatedAt":   reflect.Struct,
		}
		assertStructFields(t, reflect.TypeOf(weftlocalmodel.Journey{}), expected)
	})

	t.Run("CreateJourney", func(t *testing.T) {
		expected := map[string]reflect.Kind{
			"EpicID":      reflect.String,
			"Name":        reflect.String,
			"Description": reflect.String,
			"Priority":    reflect.Int,
			"DueDate":     reflect.Pointer,
		}
		assertStructFields(t, reflect.TypeOf(weftlocalmodel.CreateJourney{}), expected)
	})

	t.Run("UpdateJourney_pointer_fields_preserved", func(t *testing.T) {
		typ := reflect.TypeOf(weftlocalmodel.UpdateJourney{})
		pointerFields := []string{
			"EpicID", "Name", "Description", "Status", "Priority", "DueDate",
		}
		for _, name := range pointerFields {
			f, ok := typ.FieldByName(name)
			if !ok {
				t.Errorf("UpdateJourney missing field %q - extraction contract regressed", name)
				continue
			}
			if f.Type.Kind() != reflect.Pointer {
				t.Errorf("UpdateJourney.%s kind = %v, want Pointer - flattening pointer fields breaks the nil=no-change contract", name, f.Type.Kind())
			}
		}
	})
}

// TestCrossModeParity_Project_TypeIdentityPreserved asserts that the
// public proxy's Project / CreateProject / UpdateProject aliases retain
// the canonical field contract.
func TestCrossModeParity_Project_TypeIdentityPreserved(t *testing.T) {
	t.Parallel()

	t.Run("Project", func(t *testing.T) {
		expected := map[string]reflect.Kind{
			"ID":          reflect.String,
			"Name":        reflect.String,
			"Description": reflect.String,
			"Status":      reflect.String,
			"Priority":    reflect.String,
			"ProcessName": reflect.String,
			"CreatedAt":   reflect.Struct,
			"UpdatedAt":   reflect.Struct,
		}
		assertStructFields(t, reflect.TypeOf(weftlocalmodel.Project{}), expected)
	})

	t.Run("CreateProject", func(t *testing.T) {
		expected := map[string]reflect.Kind{
			"Name":        reflect.String,
			"Description": reflect.String,
			"Status":      reflect.String,
			"Priority":    reflect.String,
			"ProcessName": reflect.String,
		}
		assertStructFields(t, reflect.TypeOf(weftlocalmodel.CreateProject{}), expected)
	})

	t.Run("UpdateProject_pointer_fields_preserved", func(t *testing.T) {
		typ := reflect.TypeOf(weftlocalmodel.UpdateProject{})
		pointerFields := []string{
			"Name", "Description", "Status", "Priority", "ProcessName",
		}
		for _, name := range pointerFields {
			f, ok := typ.FieldByName(name)
			if !ok {
				t.Errorf("UpdateProject missing field %q - extraction contract regressed", name)
				continue
			}
			if f.Type.Kind() != reflect.Pointer {
				t.Errorf("UpdateProject.%s kind = %v, want Pointer - flattening pointer fields breaks the nil=no-change contract", name, f.Type.Kind())
			}
		}
	})
}

// TestCrossModeParity_Decision_TypeIdentityPreserved asserts that the
// public proxy's 11 Decision/Knowledge bridge aliases retain the
// canonical field contract.
func TestCrossModeParity_Decision_TypeIdentityPreserved(t *testing.T) {
	t.Parallel()

	t.Run("Decision", func(t *testing.T) {
		expected := map[string]reflect.Kind{
			"ID":           reflect.String,
			"ProjectID":    reflect.String,
			"Title":        reflect.String,
			"Description":  reflect.String,
			"DecisionType": reflect.String,
			"Status":       reflect.String,
			"Rationale":    reflect.String,
			"Alternatives": reflect.Slice,
			"DecidedBy":    reflect.String,
			"ImpactLevel":  reflect.String,
			"Confidence":   reflect.Float64,
			"CreatedAt":    reflect.Struct,
			"UpdatedAt":    reflect.Struct,
		}
		assertStructFields(t, reflect.TypeOf(weftlocalmodel.Decision{}), expected)
	})

	t.Run("CreateDecision", func(t *testing.T) {
		expected := map[string]reflect.Kind{
			"ProjectID":    reflect.String,
			"Title":        reflect.String,
			"Description":  reflect.String,
			"DecisionType": reflect.String,
			"Rationale":    reflect.String,
			"Alternatives": reflect.Slice,
			"DecidedBy":    reflect.String,
		}
		assertStructFields(t, reflect.TypeOf(weftlocalmodel.CreateDecision{}), expected)
	})

	t.Run("KnowledgeRelationship", func(t *testing.T) {
		expected := map[string]reflect.Kind{
			"ID":           reflect.String,
			"SourceID":     reflect.String,
			"SourceType":   reflect.String,
			"TargetID":     reflect.String,
			"TargetType":   reflect.String,
			"RelationType": reflect.String,
			"Description":  reflect.String,
			"CreatedAt":    reflect.Struct,
		}
		assertStructFields(t, reflect.TypeOf(weftlocalmodel.KnowledgeRelationship{}), expected)
	})

	t.Run("CreateRelationship", func(t *testing.T) {
		expected := map[string]reflect.Kind{
			"SourceID":     reflect.String,
			"SourceType":   reflect.String,
			"TargetID":     reflect.String,
			"TargetType":   reflect.String,
			"RelationType": reflect.String,
			"Description":  reflect.String,
		}
		assertStructFields(t, reflect.TypeOf(weftlocalmodel.CreateRelationship{}), expected)
	})

	t.Run("SearchResult", func(t *testing.T) {
		expected := map[string]reflect.Kind{
			"Items":      reflect.Slice,
			"TotalCount": reflect.Int,
			"CorpusSize": reflect.Int,
			"Query":      reflect.String,
			"Message":    reflect.String,
		}
		assertStructFields(t, reflect.TypeOf(weftlocalmodel.SearchResult{}), expected)
	})

	t.Run("SearchItem", func(t *testing.T) {
		expected := map[string]reflect.Kind{
			"ID":        reflect.String,
			"Type":      reflect.String,
			"Title":     reflect.String,
			"Rationale": reflect.String,
			"Snippet":   reflect.String,
			"Score":     reflect.Float64,
			"MatchedOn": reflect.String,
		}
		assertStructFields(t, reflect.TypeOf(weftlocalmodel.SearchItem{}), expected)
	})

	t.Run("ContextResult", func(t *testing.T) {
		expected := map[string]reflect.Kind{
			"Topic":         reflect.String,
			"Items":         reflect.Slice,
			"Relationships": reflect.Slice,
		}
		assertStructFields(t, reflect.TypeOf(weftlocalmodel.ContextResult{}), expected)
	})

	t.Run("ContextItem", func(t *testing.T) {
		expected := map[string]reflect.Kind{
			"ID":        reflect.String,
			"Type":      reflect.String,
			"Title":     reflect.String,
			"Summary":   reflect.String,
			"Relevance": reflect.Float64,
			"Path":      reflect.String,
		}
		assertStructFields(t, reflect.TypeOf(weftlocalmodel.ContextItem{}), expected)
	})

	t.Run("HistoryEntry", func(t *testing.T) {
		expected := map[string]reflect.Kind{
			"ID":           reflect.String,
			"DecisionID":   reflect.String,
			"FieldChanged": reflect.String,
			"OldValue":     reflect.String,
			"NewValue":     reflect.String,
			"ChangedBy":    reflect.String,
			"ChangedAt":    reflect.Struct,
		}
		assertStructFields(t, reflect.TypeOf(weftlocalmodel.HistoryEntry{}), expected)
	})

	t.Run("no_pointer_fields_anywhere", func(t *testing.T) {
		all := []struct {
			name string
			typ  reflect.Type
		}{
			{"Decision", reflect.TypeOf(weftlocalmodel.Decision{})},
			{"CreateDecision", reflect.TypeOf(weftlocalmodel.CreateDecision{})},
			{"KnowledgeRelationship", reflect.TypeOf(weftlocalmodel.KnowledgeRelationship{})},
			{"CreateRelationship", reflect.TypeOf(weftlocalmodel.CreateRelationship{})},
			{"SearchResult", reflect.TypeOf(weftlocalmodel.SearchResult{})},
			{"SearchItem", reflect.TypeOf(weftlocalmodel.SearchItem{})},
			{"ContextResult", reflect.TypeOf(weftlocalmodel.ContextResult{})},
			{"ContextItem", reflect.TypeOf(weftlocalmodel.ContextItem{})},
			{"HistoryEntry", reflect.TypeOf(weftlocalmodel.HistoryEntry{})},
		}
		for _, c := range all {
			c := c
			t.Run(c.name, func(t *testing.T) {
				assertNoPointerFields(t, c.name, c.typ)
			})
		}
	})
}

// TestCrossModeParity_Decision_CanonicalConstsAndHelpers asserts the
// expected enum-constant values and helper-var bindings are present on
// the public proxy and resolve through the alias chain.
func TestCrossModeParity_Decision_CanonicalConstsAndHelpers(t *testing.T) {
	t.Parallel()

	t.Run("RelationType", func(t *testing.T) {
		expected := map[string]string{
			"RelationTypeSupersedes":    "supersedes",
			"RelationTypeConflictsWith": "conflicts_with",
			"RelationTypeInfluences":    "influences",
			"RelationTypeParentChild":   "parent_child",
			"RelationTypeRelated":       "related",
		}
		got := map[string]string{
			"RelationTypeSupersedes":    weftlocalmodel.RelationTypeSupersedes,
			"RelationTypeConflictsWith": weftlocalmodel.RelationTypeConflictsWith,
			"RelationTypeInfluences":    weftlocalmodel.RelationTypeInfluences,
			"RelationTypeParentChild":   weftlocalmodel.RelationTypeParentChild,
			"RelationTypeRelated":       weftlocalmodel.RelationTypeRelated,
		}
		assertConstValues(t, expected, got)
	})

	t.Run("DecisionType", func(t *testing.T) {
		expected := map[string]string{
			"DecisionTypeArchitectural": "architectural",
			"DecisionTypeFeature":       "feature",
			"DecisionTypeTechnical":     "technical",
			"DecisionTypeProcess":       "process",
			"DecisionTypeStrategic":     "strategic",
		}
		got := map[string]string{
			"DecisionTypeArchitectural": weftlocalmodel.DecisionTypeArchitectural,
			"DecisionTypeFeature":       weftlocalmodel.DecisionTypeFeature,
			"DecisionTypeTechnical":     weftlocalmodel.DecisionTypeTechnical,
			"DecisionTypeProcess":       weftlocalmodel.DecisionTypeProcess,
			"DecisionTypeStrategic":     weftlocalmodel.DecisionTypeStrategic,
		}
		assertConstValues(t, expected, got)
	})

	t.Run("DecidedBy", func(t *testing.T) {
		expected := map[string]string{
			"DecidedByHuman": "human",
			"DecidedByAgent": "agent",
		}
		got := map[string]string{
			"DecidedByHuman": weftlocalmodel.DecidedByHuman,
			"DecidedByAgent": weftlocalmodel.DecidedByAgent,
		}
		assertConstValues(t, expected, got)
	})

	t.Run("DecisionStatus", func(t *testing.T) {
		expected := map[string]string{
			"DecisionStatusProposed":    "proposed",
			"DecisionStatusApproved":    "approved",
			"DecisionStatusImplemented": "implemented",
			"DecisionStatusRejected":    "rejected",
			"DecisionStatusSuperseded":  "superseded",
		}
		got := map[string]string{
			"DecisionStatusProposed":    weftlocalmodel.DecisionStatusProposed,
			"DecisionStatusApproved":    weftlocalmodel.DecisionStatusApproved,
			"DecisionStatusImplemented": weftlocalmodel.DecisionStatusImplemented,
			"DecisionStatusRejected":    weftlocalmodel.DecisionStatusRejected,
			"DecisionStatusSuperseded":  weftlocalmodel.DecisionStatusSuperseded,
		}
		assertConstValues(t, expected, got)
	})

	t.Run("ValidDecidedBy", func(t *testing.T) {
		if weftlocalmodel.ValidDecidedBy == nil {
			t.Fatalf("ValidDecidedBy var binding is nil - public-proxy `var = pkg.Func` re-export missing")
		}
		if !weftlocalmodel.ValidDecidedBy(weftlocalmodel.DecidedByHuman) {
			t.Errorf("ValidDecidedBy(%q) = false, want true", weftlocalmodel.DecidedByHuman)
		}
		if weftlocalmodel.ValidDecidedBy("nobody") {
			t.Errorf("ValidDecidedBy(\"nobody\") = true, want false - predicate forwarded to wrong impl")
		}
	})

	t.Run("ValidDecisionType", func(t *testing.T) {
		if weftlocalmodel.ValidDecisionType == nil {
			t.Fatalf("ValidDecisionType var binding is nil - public-proxy re-export missing")
		}
		if !weftlocalmodel.ValidDecisionType(weftlocalmodel.DecisionTypeArchitectural) {
			t.Errorf("ValidDecisionType(%q) = false, want true", weftlocalmodel.DecisionTypeArchitectural)
		}
		if weftlocalmodel.ValidDecisionType("invented") {
			t.Errorf("ValidDecisionType(\"invented\") = true, want false")
		}
	})

	t.Run("ValidDecisionStatus", func(t *testing.T) {
		if weftlocalmodel.ValidDecisionStatus == nil {
			t.Fatalf("ValidDecisionStatus var binding is nil - public-proxy re-export missing")
		}
		if !weftlocalmodel.ValidDecisionStatus(weftlocalmodel.DecisionStatusProposed) {
			t.Errorf("ValidDecisionStatus(%q) = false, want true", weftlocalmodel.DecisionStatusProposed)
		}
		if weftlocalmodel.ValidDecisionStatus("limbo") {
			t.Errorf("ValidDecisionStatus(\"limbo\") = true, want false")
		}
	})

	t.Run("ValidRelationType", func(t *testing.T) {
		if weftlocalmodel.ValidRelationType == nil {
			t.Fatalf("ValidRelationType var binding is nil - public-proxy re-export missing")
		}
		if !weftlocalmodel.ValidRelationType(weftlocalmodel.RelationTypeSupersedes) {
			t.Errorf("ValidRelationType(%q) = false, want true", weftlocalmodel.RelationTypeSupersedes)
		}
		if weftlocalmodel.ValidRelationType("contradicts") {
			t.Errorf("ValidRelationType(\"contradicts\") = true, want false")
		}
	})

	t.Run("AllDecisionStatuses", func(t *testing.T) {
		if weftlocalmodel.AllDecisionStatuses == nil {
			t.Fatalf("AllDecisionStatuses var binding is nil - public-proxy re-export missing")
		}
		got := weftlocalmodel.AllDecisionStatuses()
		want := []string{
			weftlocalmodel.DecisionStatusProposed,
			weftlocalmodel.DecisionStatusApproved,
			weftlocalmodel.DecisionStatusImplemented,
			weftlocalmodel.DecisionStatusRejected,
			weftlocalmodel.DecisionStatusSuperseded,
		}
		assertSameSet(t, want, got)
	})

	t.Run("AllRelationTypes", func(t *testing.T) {
		if weftlocalmodel.AllRelationTypes == nil {
			t.Fatalf("AllRelationTypes var binding is nil - public-proxy re-export missing")
		}
		got := weftlocalmodel.AllRelationTypes()
		want := []string{
			weftlocalmodel.RelationTypeSupersedes,
			weftlocalmodel.RelationTypeConflictsWith,
			weftlocalmodel.RelationTypeInfluences,
			weftlocalmodel.RelationTypeParentChild,
			weftlocalmodel.RelationTypeRelated,
		}
		assertSameSet(t, want, got)
	})

}

// assertStructFields checks a reflected struct type has each expected
// field at the expected reflect.Kind. Extra fields are tolerated; missing
// fields and kind mismatches are rejected.
func assertStructFields(t *testing.T, typ reflect.Type, expected map[string]reflect.Kind) {
	t.Helper()
	if typ.Kind() != reflect.Struct {
		t.Fatalf("type %s kind = %v, want Struct - alias chain replaced by something non-struct", typ, typ.Kind())
	}
	for name, wantKind := range expected {
		f, ok := typ.FieldByName(name)
		if !ok {
			t.Errorf("type %s missing field %q - alias chain dropped a load-bearing field", typ, name)
			continue
		}
		if f.Type.Kind() != wantKind {
			t.Errorf("type %s field %q kind = %v, want %v - JSON contract or storage scan would break", typ, name, f.Type.Kind(), wantKind)
		}
	}
}

func assertNoPointerFields(t *testing.T, name string, typ reflect.Type) {
	t.Helper()
	if typ.Kind() != reflect.Struct {
		t.Fatalf("%s kind = %v, want Struct - alias chain replaced by something non-struct", name, typ.Kind())
	}
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		if f.Type.Kind() == reflect.Pointer {
			t.Errorf("%s.%s is %v - Decision vertical has no Update* surface, pointer fields are an extraction-architecture regression", name, f.Name, f.Type.Kind())
		}
	}
}

func assertConstValues(t *testing.T, expected, got map[string]string) {
	t.Helper()
	for name, want := range expected {
		have, ok := got[name]
		if !ok {
			t.Errorf("const %s not present in actual map - test bug or alias chain regression", name)
			continue
		}
		if have != want {
			t.Errorf("const %s = %q, want %q - canonical literal changed or alias chain forwards wrong value", name, have, want)
		}
	}
}

func assertSameSet(t *testing.T, want, got []string) {
	t.Helper()
	if len(want) != len(got) {
		t.Errorf("set size = %d, want %d - enumerator returned wrong-size slice (want=%v got=%v)", len(got), len(want), want, got)
		return
	}
	wantSet := make(map[string]struct{}, len(want))
	for _, v := range want {
		wantSet[v] = struct{}{}
	}
	for _, v := range got {
		if _, ok := wantSet[v]; !ok {
			t.Errorf("enumerator returned %q not in want set %v - alias chain forwards wrong slice", v, want)
		}
	}
}
