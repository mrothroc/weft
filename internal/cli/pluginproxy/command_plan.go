package pluginproxy

import (
	"reflect"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
)

type commandPlanOp int

const (
	addOp commandPlanOp = iota
	skipOp
	replaceOp
	dropBothOp
	refreshRouteOp
)

type commandPlanSkipReason int

const (
	skipDroppedConflict commandPlanSkipReason = iota
	skipHostCollision
	skipLowerRank
)

type commandPlanDecision struct {
	action     string
	op         commandPlanOp
	sub        *cobra.Command
	current    *cobra.Command
	route      registeredActionTool
	skipReason commandPlanSkipReason
}

func resolveCommandPlan(
	bt app.ActiveBundleTool,
	builtSubcommands []*cobra.Command,
	existingChildren map[string]*cobra.Command,
	registeredRoutes map[string]registeredActionTool,
	droppedActions map[string]int,
) []commandPlanDecision {
	children := copyCommandMap(existingChildren)
	routes := copyRouteMap(registeredRoutes)
	dropped := copyRankMap(droppedActions)

	plan := make([]commandPlanDecision, 0, len(builtSubcommands))
	for _, sub := range builtSubcommands {
		name := sub.Name()
		if rank, ok := dropped[name]; ok && bt.SourceRank <= rank {
			plan = append(plan, commandPlanDecision{
				action:     name,
				op:         skipOp,
				sub:        sub,
				skipReason: skipDroppedConflict,
			})
			continue
		}

		current := children[name]
		if current == nil {
			plan = append(plan, commandPlanDecision{action: name, op: addOp, sub: sub})
			setPlannedChild(children, sub)
			routes[name] = registeredActionTool{tool: bt, command: sub}
			continue
		}

		route, routed := routes[name]
		if !routed || route.command != current {
			plan = append(plan, commandPlanDecision{
				action:     name,
				op:         skipOp,
				sub:        sub,
				current:    current,
				skipReason: skipHostCollision,
			})
			continue
		}

		ownerUnchanged := sameOwner(route.tool, bt)
		if ownerUnchanged && sameActionShape(route.tool, bt, name) {
			plan = append(plan, commandPlanDecision{
				action:  name,
				op:      refreshRouteOp,
				sub:     sub,
				current: current,
				route:   route,
			})
			routes[name] = registeredActionTool{tool: bt, command: current}
			continue
		}

		switch {
		case ownerUnchanged || bt.SourceRank > route.tool.SourceRank:
			plan = append(plan, commandPlanDecision{
				action:  name,
				op:      replaceOp,
				sub:     sub,
				current: current,
				route:   route,
			})
			removePlannedChild(children, current)
			setPlannedChild(children, sub)
			routes[name] = registeredActionTool{tool: bt, command: sub}
		case bt.SourceRank < route.tool.SourceRank:
			plan = append(plan, commandPlanDecision{
				action:     name,
				op:         skipOp,
				sub:        sub,
				current:    current,
				route:      route,
				skipReason: skipLowerRank,
			})
		default:
			plan = append(plan, commandPlanDecision{
				action:  name,
				op:      dropBothOp,
				sub:     sub,
				current: current,
				route:   route,
			})
			removePlannedChild(children, current)
			delete(routes, name)
			dropped[name] = bt.SourceRank
		}
	}
	return plan
}

func sameOwner(a, b app.ActiveBundleTool) bool {
	return a.OwnerPlugin != "" && a.OwnerPlugin == b.OwnerPlugin
}

func sameActionShape(a, b app.ActiveBundleTool, action string) bool {
	aSchema, bSchema := actionFlagSchema(a, action), actionFlagSchema(b, action)
	return a.Description == b.Description &&
		pickPositionalIDProperty(aSchema, a.PositionalID, a.Schema) == pickPositionalIDProperty(bSchema, b.PositionalID, b.Schema) &&
		reflect.DeepEqual(aSchema, bSchema) &&
		reflect.DeepEqual(actionRequirementContract(a, action), actionRequirementContract(b, action))
}

func sameBareShape(a, b app.ActiveBundleTool) bool {
	return a.Description == b.Description && reflect.DeepEqual(a.Schema, b.Schema)
}

func copyCommandMap(in map[string]*cobra.Command) map[string]*cobra.Command {
	out := make(map[string]*cobra.Command, len(in))
	for name, cmd := range in {
		out[name] = cmd
	}
	return out
}

func copyRouteMap(in map[string]registeredActionTool) map[string]registeredActionTool {
	out := make(map[string]registeredActionTool, len(in))
	for name, route := range in {
		out[name] = route
	}
	return out
}

func copyRankMap(in map[string]int) map[string]int {
	out := make(map[string]int, len(in))
	for name, rank := range in {
		out[name] = rank
	}
	return out
}

func setPlannedChild(children map[string]*cobra.Command, cmd *cobra.Command) {
	children[cmd.Name()] = cmd
	for _, alias := range cmd.Aliases {
		children[alias] = cmd
	}
}

func removePlannedChild(children map[string]*cobra.Command, cmd *cobra.Command) {
	for name, child := range children {
		if child == cmd {
			delete(children, name)
		}
	}
}
