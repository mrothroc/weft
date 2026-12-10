package gate

import (
	"encoding/json"
	"errors"
	"fmt"
)

// TypedContract specifies the guarantee families that a task assignment
// carries. It defines what must be verified and how many revision attempts
// are permitted before escalation.
type TypedContract struct {
	// Guarantees maps guarantee type alphas (e.g., "structural",
	// "behavioral", "consistency") to their specifications.
	Guarantees map[string]Guarantee `json:"guarantees"`

	// RevisionBudget is the maximum number of retry attempts before
	// the contract escalates. Zero means no retries are allowed.
	RevisionBudget int `json:"revision_budget"`
}

// Guarantee is a single guarantee specification within a typed contract.
type Guarantee struct {
	// Type is the guarantee type alpha (e.g., "structural", "behavioral").
	Type string `json:"type"`

	// Description is a human-readable explanation of what this guarantee covers.
	Description string `json:"description"`

	// GateFamilyName identifies which gate family verifies this guarantee.
	GateFamilyName string `json:"gate_family_name"`

	// Required indicates whether this guarantee must be satisfied for
	// the contract to be considered fulfilled.
	Required bool `json:"required"`
}

// Validate checks that the contract is well-formed. It returns an error
// if the contract has no guarantees, a negative revision budget, or any
// guarantee with missing fields.
func (c *TypedContract) Validate() error {
	if len(c.Guarantees) == 0 {
		return errors.New("contract has no guarantees")
	}
	if c.RevisionBudget < 0 {
		return fmt.Errorf("revision budget must be non-negative, got %d", c.RevisionBudget)
	}
	for key, g := range c.Guarantees {
		if g.Type == "" {
			return fmt.Errorf("guarantee %q has empty type", key)
		}
		if g.GateFamilyName == "" {
			return fmt.Errorf("guarantee %q has empty gate family name", key)
		}
	}
	return nil
}

// Ensure TypedContract supports JSON round-tripping via standard interfaces.
var (
	_ json.Marshaler   = (*TypedContract)(nil)
	_ json.Unmarshaler = (*TypedContract)(nil)
)

// MarshalJSON implements json.Marshaler.
func (c TypedContract) MarshalJSON() ([]byte, error) {
	type Alias TypedContract
	return json.Marshal(Alias(c))
}

// UnmarshalJSON implements json.Unmarshaler.
func (c *TypedContract) UnmarshalJSON(data []byte) error {
	type Alias TypedContract
	var a Alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*c = TypedContract(a)
	return nil
}
