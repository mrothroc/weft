package workflowstate

import "testing"

func TestCompletionProjectionIsStructural(t *testing.T) {
	for _, name := range []string{"processing", "renamed-position"} {
		for _, role := range []struct {
			name, action, want             string
			terminal, claimTarget, initial bool
		}{
			{name: "work", action: "implement", want: "in_progress"},
			{name: "design", action: "design", want: "needs_design"},
			{name: "claim-target", claimTarget: true, want: "claimed"},
			{name: "success", terminal: true, want: "completed"},
			{name: "initial", initial: true, want: "todo"},
		} {
			t.Run(name+"/"+role.name, func(t *testing.T) {
				d := Definition{Name: "structural", Initial: "entry", States: []State{{Name: "entry"}, {Name: name, ExecutorAction: role.action, Terminal: role.terminal, TerminalKind: "success"}}}
				if role.claimTarget {
					d.States[0].Claimable = true
					d.States[0].ClaimTarget = name
				}
				if role.initial {
					d.Initial = name
				}
				c := completionCase("structural", DefinitionRef{Inline: &d}, name, nil, name, "", nil, nil)
				got := selectExpectations([]Case{c}, Capabilities{CanonicalOnlyStatus: true})[0].Want[0].Result
				if got.Status != role.want || got.RecordedState != name {
					t.Fatalf("got status=%q recorded=%q; want status=%q recorded=%q", got.Status, got.RecordedState, role.want, name)
				}
			})
		}
	}
}

func TestCompletionProjectionPrecedence(t *testing.T) {
	for _, name := range []string{"checking", "arbitrary-state"} {
		for _, row := range []struct {
			role, want string
			state      State
			gates      []Binding
		}{
			{role: "storage", want: "blocked", state: State{StorageProjection: "blocked"}},
			{role: "explicit-route", want: "reviewing", state: State{StatusProjection: "reviewing", StorageProjection: "blocked", Terminal: true, TerminalKind: "success"}},
			{role: "failure", want: "cancelled", state: State{Terminal: true, TerminalKind: "failure", ExecutorAction: "implement", Claimable: true}},
			{role: "gate-from", want: "design_ready", gates: []Binding{{From: name, To: "other", Check: "design_review"}}},
			{role: "gate-to", want: "ready_for_implementation", gates: []Binding{{From: "other", To: name, Check: "design_review"}}},
			{role: "claimable", want: "todo", state: State{Claimable: true}},
		} {
			t.Run(name+"/"+row.role, func(t *testing.T) {
				row.state.Name = name
				d := &Definition{Initial: "entry", States: []State{row.state}, Gates: row.gates}
				if got := completionProjection(d, name); got != row.want {
					t.Fatalf("got %q, want %q", got, row.want)
				}
			})
		}
	}
	for _, name := range []string{"claimed", "needs_design", "design_ready", "ready_for_implementation", "in_progress"} {
		d := &Definition{Initial: name, States: []State{{Name: name, ExecutorAction: "design", Claimable: true}}}
		if got := completionProjection(d, name); got != name {
			t.Errorf("canonical entry %q projected to %q", name, got)
		}
	}
}

func TestCompletionProjectionRequiresRole(t *testing.T) {
	// A known state with no role must not acquire meaning from its spelling.
	for _, name := range []string{"checking", "parked", "unclassified"} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("roleless fixture must require an explicit storage projection")
				}
			}()
			completionProjection(&Definition{States: []State{{Name: name}}}, name)
		})
	}
}
