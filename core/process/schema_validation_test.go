package process

import (
	"strings"
	"testing"
)

func TestVerifyStates_AllowsSchemaSuperset(t *testing.T) {
	def := &ProcessDefinition{
		Name: "task-lifecycle",
		States: map[string]State{
			"todo":        {Name: "todo"},
			"in_progress": {Name: "in_progress"},
			"completed":   {Name: "completed"},
		},
	}

	err := VerifyStates(def, []string{"todo", "in_progress", "completed", "blocked"}, "task status")
	if err != nil {
		t.Fatalf("VerifyStates returned unexpected error: %v", err)
	}
}

func TestVerifyStates_RejectsUnknownWorkflowState(t *testing.T) {
	def := &ProcessDefinition{
		Name: "release-lifecycle",
		States: map[string]State{
			"planned":   {Name: "planned"},
			"deployed":  {Name: "deployed"},
			"shipped":   {Name: "shipped"},
			"cancelled": {Name: "cancelled"},
		},
	}

	err := VerifyStates(def, []string{"planned", "deployed", "cancelled"}, "release status")
	if err == nil {
		t.Fatal("VerifyStates returned nil error for unknown workflow state")
	}
	if !strings.Contains(err.Error(), "shipped") {
		t.Fatalf("VerifyStates error %q does not mention offending state", err)
	}
	if !strings.Contains(err.Error(), "release status") {
		t.Fatalf("VerifyStates error %q does not mention entity name", err)
	}
}

func TestValidateAgainstSchema_RejectsSchemaStateMissingFromWorkflow(t *testing.T) {
	def := &ProcessDefinition{
		Name: "release-lifecycle",
		States: map[string]State{
			"planned":     {Name: "planned"},
			"in_progress": {Name: "in_progress"},
			"deployed":    {Name: "deployed"},
		},
	}

	err := ValidateAgainstSchema(def, []string{"planned", "in_progress", "deployed", "archived"}, "release status", SchemaValidationOptions{})
	if err == nil {
		t.Fatal("ValidateAgainstSchema returned nil error for schema-only state")
	}
	if !strings.Contains(err.Error(), "archived") {
		t.Fatalf("ValidateAgainstSchema error %q does not mention offending schema state", err)
	}
	if !strings.Contains(err.Error(), "release-lifecycle") {
		t.Fatalf("ValidateAgainstSchema error %q does not mention process name", err)
	}
}

func TestValidateAgainstSchema_AllowsDeprecatedSchemaState(t *testing.T) {
	def := &ProcessDefinition{
		Name: "release-lifecycle",
		States: map[string]State{
			"planned":     {Name: "planned"},
			"in_progress": {Name: "in_progress"},
			"deployed":    {Name: "deployed"},
		},
	}

	err := ValidateAgainstSchema(def, []string{"planned", "in_progress", "deployed", "archived"}, "release status", SchemaValidationOptions{
		DeprecatedSchemaStates: []string{"archived"},
	})
	if err != nil {
		t.Fatalf("ValidateAgainstSchema returned unexpected error: %v", err)
	}
}
