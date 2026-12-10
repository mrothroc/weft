package assets

import (
	"fmt"
	"sort"

	"wefthq.dev/weft/internal/plugin"
)

// Aggregate is the pure entry point for active-plugin
// asset aggregation. It walks the supplied plugins in order, resolving
// install_as collisions on bundle.skills[] per the conflict_policy and
// rejecting any collision on bundle.slash_commands[].
//
// Inputs:
//   - plugins: caller-supplied slice already filtered to active and
//     not-disabled plugins, ordered as the caller wishes override
//     resolution to consider them.
//
// Output:
//   - *MergedAssets with deterministically sorted Skills, SlashCommands,
//     and Warnings. Returns nil + non-nil error on hard failures
//     (skill collision under "error" policy, override-policy collision
//     missing the required override target, namespace-stem ambiguity,
//     slash command collision, or self-override leak from validation).
//
// Aggregate has no side effects; it does not read or write files and
// makes no calls into the plugin manager. Run it as many times as you
// like — outputs are deterministic for identical inputs.
func Aggregate(plugins []PluginBundle) (*MergedAssets, error) {
	state := newResolver()

	// Phase A — skills.
	for _, pb := range plugins {
		if pb.Bundle == nil {
			continue
		}
		for i := range pb.Bundle.Skills {
			s := &pb.Bundle.Skills[i]
			if err := state.applySkill(pb.PluginName, s); err != nil {
				return nil, err
			}
		}
	}

	// Phase B — slash commands. Independent keyspace, simpler rules.
	commands, err := aggregateSlashCommands(plugins)
	if err != nil {
		return nil, err
	}

	return &MergedAssets{
		Skills:        state.finalize(),
		SlashCommands: commands,
		Warnings:      sortWarnings(state.warnings),
	}, nil
}

// resolver carries the live, mutable state used during a single
// Aggregate invocation. It is intentionally not exported — all
// mutation is internal to this file.
type resolver struct {
	// liveByKey is the active skill keyspace, keyed by InstallFilename.
	liveByKey map[string]*MergedSkill
	// refIndex maps "<plugin>/<id>" → current InstallFilename for any
	// live skill. Used to look up override targets in O(1).
	refIndex map[string]string
	// tombstones records "<plugin>/<id>" pairs that were dropped by an
	// override during this run. Used to distinguish "target missing"
	// from "target already dropped".
	tombstones map[string]struct{}
	// taintedStems records install stems that were previously contested
	// by a namespace conflict. Once a stem is tainted, every later
	// asset requesting it must also namespace, even though the
	// original colliders have moved out of the keyspace. Without this,
	// a third plugin arriving at the contested stem would silently
	// claim it.
	taintedStems map[string]struct{}
	// warnings accumulates non-fatal events; sorted at finalize.
	warnings []AggregationWarning
}

func newResolver() *resolver {
	return &resolver{
		liveByKey:    make(map[string]*MergedSkill),
		refIndex:     make(map[string]string),
		tombstones:   make(map[string]struct{}),
		taintedStems: make(map[string]struct{}),
	}
}

// applySkill processes a single skill in load order, mutating r's
// keyspace. Returns a non-nil error on hard failures only.
func (r *resolver) applySkill(pluginName string, s *plugin.BundleSkill) error {
	requestedStem := s.InstallAs
	if requestedStem == "" {
		requestedStem = s.ID
	}
	policy := s.ConflictPolicy
	if policy == "" {
		policy = "namespace"
	}
	sourceRef := pluginName + "/" + s.ID

	// Defensive: validation rejects self-overrides, but Aggregate is
	// also called with hand-built test inputs that may bypass the
	// validator. Reject here so the algorithm cannot silently honor a
	// nonsense override.
	for _, ref := range s.Overrides {
		if ref == sourceRef {
			return fmt.Errorf("skill %s declares overrides[%q] referencing itself; self-overrides are not permitted", sourceRef, ref)
		}
	}

	existing, hit := r.liveByKey[requestedStem]
	if !hit {
		// No live asset at the requested stem. If the stem has been
		// tainted by a previous namespace collision, the asset still
		// cannot canonically claim it: a third arrival at a contested
		// stem must namespace (under namespace policy) or fail (under
		// error policy). The override policy never reaches this branch
		// in tainted form because override requires a live target by
		// definition; if the stem is tainted but empty, there is no
		// live target to override, which the validator's collision
		// rule (override requires the existing ref) would reject.
		if _, tainted := r.taintedStems[requestedStem]; tainted {
			switch policy {
			case "error":
				return fmt.Errorf(
					"skill install name %q previously contested by a namespace conflict; %s declared conflict_policy=error and cannot canonically claim a tainted stem",
					requestedStem, sourceRef,
				)
			case "override":
				return fmt.Errorf(
					"skill %s declares conflict_policy=override for install name %q but the stem was previously contested and no live target exists to override",
					sourceRef, requestedStem,
				)
			case "namespace":
				incomingNew := pluginName + "-" + s.ID
				if other, exists := r.liveByKey[incomingNew]; exists {
					otherRef := other.SourcePlugin + "/" + other.SourceID
					return fmt.Errorf(
						"namespace conflict policy produced ambiguous stem %q for %s and %s; rename one of the assets or set explicit install_as values",
						incomingNew, sourceRef, otherRef,
					)
				}
				live := r.buildSkill(pluginName, s, requestedStem, incomingNew)
				r.classifyOverridesNoCollision(&live, s.Overrides)
				r.liveByKey[incomingNew] = &live
				r.refIndex[sourceRef] = incomingNew
				r.warnings = append(r.warnings, AggregationWarning{
					Code:       WarnNamespaceRename,
					SourceRef:  sourceRef,
					InstallKey: incomingNew,
					Message: fmt.Sprintf(
						"skill %s renamed install filename %q -> %q (namespace conflict resolution; stem previously contested)",
						sourceRef, requestedStem, incomingNew,
					),
				})
				return nil
			}
		}
		// Happy path — no install_as collision and stem is clean.
		live := r.buildSkill(pluginName, s, requestedStem, requestedStem)
		r.classifyOverridesNoCollision(&live, s.Overrides)
		r.liveByKey[requestedStem] = &live
		r.refIndex[sourceRef] = requestedStem
		return nil
	}

	existingRef := existing.SourcePlugin + "/" + existing.SourceID

	switch policy {
	case "error":
		return fmt.Errorf(
			"skill install name %q declared by %s and %s; incoming policy is error",
			requestedStem, existingRef, sourceRef,
		)

	case "override":
		// The incoming skill must explicitly name the live colliding
		// asset in its overrides[] list. Any other behavior would let
		// a typo drop the wrong asset silently.
		if !containsRef(s.Overrides, existingRef) {
			return fmt.Errorf(
				"skill %s declares conflict_policy=override for install name %q but does not list required override target %s",
				sourceRef, requestedStem, existingRef,
			)
		}
		// Drop existing.
		delete(r.refIndex, existingRef)
		delete(r.liveByKey, requestedStem)
		r.tombstones[existingRef] = struct{}{}
		// Insert incoming, recording the applied override and any
		// other overrides the manifest declared.
		live := r.buildSkill(pluginName, s, requestedStem, requestedStem)
		live.OverridesApplied = append(live.OverridesApplied, existingRef)
		// Classify any non-applied overrides (entries other than the
		// one we just used).
		for _, ref := range s.Overrides {
			if ref == existingRef {
				continue
			}
			r.classifyOneOverride(&live, sourceRef, ref, requestedStem)
		}
		r.liveByKey[requestedStem] = &live
		r.refIndex[sourceRef] = requestedStem
		return nil

	case "namespace":
		// Rename BOTH sides to "<plugin>-<id>" stem. We also detect
		// post-rename collisions (which happen when, e.g., one plugin
		// is named "foo-bar" with id "baz" and another is "foo" with
		// id "bar-baz" — both produce "foo-bar-baz"). We hard-error
		// rather than silently disambiguate.
		existingNew := existing.SourcePlugin + "-" + existing.SourceID
		incomingNew := pluginName + "-" + s.ID

		if existingNew == incomingNew {
			return fmt.Errorf(
				"namespace conflict policy produced ambiguous stem %q for %s and %s; rename one of the assets or set explicit install_as values",
				existingNew, existingRef, sourceRef,
			)
		}
		if other, exists := r.liveByKey[existingNew]; exists {
			otherRef := other.SourcePlugin + "/" + other.SourceID
			if otherRef != existingRef {
				return fmt.Errorf(
					"namespace conflict policy produced ambiguous stem %q for %s and %s; rename one of the assets or set explicit install_as values",
					existingNew, existingRef, otherRef,
				)
			}
		}
		if other, exists := r.liveByKey[incomingNew]; exists {
			otherRef := other.SourcePlugin + "/" + other.SourceID
			return fmt.Errorf(
				"namespace conflict policy produced ambiguous stem %q for %s and %s; rename one of the assets or set explicit install_as values",
				incomingNew, sourceRef, otherRef,
			)
		}

		// Move existing under its namespaced stem and taint the
		// originally-requested stem so later arrivals also namespace.
		delete(r.liveByKey, requestedStem)
		existing.InstallFilename = existingNew
		r.liveByKey[existingNew] = existing
		r.refIndex[existingRef] = existingNew
		r.taintedStems[requestedStem] = struct{}{}
		r.warnings = append(r.warnings, AggregationWarning{
			Code:       WarnNamespaceRename,
			SourceRef:  existingRef,
			InstallKey: existingNew,
			Message: fmt.Sprintf(
				"skill %s renamed install filename %q -> %q (namespace conflict resolution)",
				existingRef, requestedStem, existingNew,
			),
		})

		// Insert incoming under its namespaced stem.
		live := r.buildSkill(pluginName, s, requestedStem, incomingNew)
		r.classifyOverridesNoCollision(&live, s.Overrides)
		r.liveByKey[incomingNew] = &live
		r.refIndex[sourceRef] = incomingNew
		r.warnings = append(r.warnings, AggregationWarning{
			Code:       WarnNamespaceRename,
			SourceRef:  sourceRef,
			InstallKey: incomingNew,
			Message: fmt.Sprintf(
				"skill %s renamed install filename %q -> %q (namespace conflict resolution)",
				sourceRef, requestedStem, incomingNew,
			),
		})
		return nil

	default:
		// validateConflictPolicy rejects unknown values, but be defensive.
		return fmt.Errorf("skill %s has unrecognized conflict_policy %q", sourceRef, policy)
	}
}

// buildSkill copies the relevant fields from a BundleSkill into a
// MergedSkill, applying the priority default and capturing the
// requested-vs-final stem split for provenance.
func (r *resolver) buildSkill(pluginName string, s *plugin.BundleSkill, requested, final string) MergedSkill {
	priority := plugin.DefaultBundlePriority
	if s.Priority != nil {
		priority = *s.Priority
	}
	return MergedSkill{
		SourcePlugin:         pluginName,
		SourceID:             s.ID,
		Path:                 s.Path,
		RequestedInstallStem: requested,
		InstallFilename:      final,
		Title:                s.Title,
		Description:          s.Description,
		TargetClients:        s.TargetClients,
		Priority:             priority,
		Tags:                 s.Tags,
	}
}

// classifyOverridesNoCollision is the override-classification path used
// when the incoming asset did NOT collide on install_as. Every override
// entry is either:
//   - matching a live asset (under a different key) → "override
//     unapplied, no collision" warning + add to OverridesMissing
//   - matching a tombstone → "override target already dropped" warning
//   - add to OverridesMissing
//   - matching nothing → "override target missing" warning + add to
//     OverridesMissing
//
// In none of these cases does the incoming asset displace a live one.
func (r *resolver) classifyOverridesNoCollision(live *MergedSkill, overrides []string) {
	srcRef := live.SourcePlugin + "/" + live.SourceID
	for _, ref := range overrides {
		r.classifyOneOverride(live, srcRef, ref, live.InstallFilename)
	}
}

// classifyOneOverride handles a single override entry that did NOT cause
// the destructive collision being resolved. Used both in the no-collision
// path and when an override-policy skill listed multiple overrides but
// only one matched the live colliding asset.
func (r *resolver) classifyOneOverride(live *MergedSkill, sourceRef, targetRef, installKey string) {
	switch {
	case r.refIndex[targetRef] != "":
		// Live asset present under a different key. The override
		// expressed intent but had no destructive effect.
		live.OverridesMissing = append(live.OverridesMissing, targetRef)
		r.warnings = append(r.warnings, AggregationWarning{
			Code:       WarnOverrideUnappliedNoCollision,
			SourceRef:  sourceRef,
			TargetRef:  targetRef,
			InstallKey: installKey,
			Message: fmt.Sprintf(
				"skill %s declares overrides[%q] but %s is live under a different install key; both are kept",
				sourceRef, targetRef, targetRef,
			),
		})
	case isTombstoned(r.tombstones, targetRef):
		live.OverridesMissing = append(live.OverridesMissing, targetRef)
		r.warnings = append(r.warnings, AggregationWarning{
			Code:       WarnOverrideTargetAlreadyDropped,
			SourceRef:  sourceRef,
			TargetRef:  targetRef,
			InstallKey: installKey,
			Message: fmt.Sprintf(
				"skill %s declares overrides[%q] but %s was already dropped by an earlier override",
				sourceRef, targetRef, targetRef,
			),
		})
	default:
		live.OverridesMissing = append(live.OverridesMissing, targetRef)
		r.warnings = append(r.warnings, AggregationWarning{
			Code:       WarnOverrideTargetMissing,
			SourceRef:  sourceRef,
			TargetRef:  targetRef,
			InstallKey: installKey,
			Message: fmt.Sprintf(
				"skill %s declares overrides[%q] but %s is not present in the merged inputs",
				sourceRef, targetRef, targetRef,
			),
		})
	}
}

// finalize extracts and sorts the live skills into the output slice.
func (r *resolver) finalize() []MergedSkill {
	out := make([]MergedSkill, 0, len(r.liveByKey))
	for _, sk := range r.liveByKey {
		out = append(out, *sk)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].InstallFilename != out[j].InstallFilename {
			return out[i].InstallFilename < out[j].InstallFilename
		}
		if out[i].SourcePlugin != out[j].SourcePlugin {
			return out[i].SourcePlugin < out[j].SourcePlugin
		}
		return out[i].SourceID < out[j].SourceID
	})
	return out
}

// aggregateSlashCommands resolves the slash-command keyspace. Slash
// commands have no namespace/override semantics — collisions are always
// hard errors, matching the validator's restriction that conflict_policy
// must be "error" (or empty).
func aggregateSlashCommands(plugins []PluginBundle) ([]MergedSlashCommand, error) {
	live := make(map[string]MergedSlashCommand)
	for _, pb := range plugins {
		if pb.Bundle == nil {
			continue
		}
		for i := range pb.Bundle.SlashCommands {
			c := &pb.Bundle.SlashCommands[i]
			if existing, hit := live[c.Command]; hit {
				return nil, fmt.Errorf(
					"slash command \"/%s\" declared by %s/%s and %s/%s; slash commands cannot be safely composed, overridden, or namespaced",
					c.Command,
					existing.SourcePlugin, existing.SourceID,
					pb.PluginName, c.ID,
				)
			}
			live[c.Command] = buildSlashCommand(pb.PluginName, c)
		}
	}
	out := make([]MergedSlashCommand, 0, len(live))
	for _, c := range live {
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Command != out[j].Command {
			return out[i].Command < out[j].Command
		}
		if out[i].SourcePlugin != out[j].SourcePlugin {
			return out[i].SourcePlugin < out[j].SourcePlugin
		}
		return out[i].SourceID < out[j].SourceID
	})
	return out, nil
}

func buildSlashCommand(pluginName string, c *plugin.BundleSlashCommand) MergedSlashCommand {
	priority := plugin.DefaultBundlePriority
	if c.Priority != nil {
		priority = *c.Priority
	}
	return MergedSlashCommand{
		SourcePlugin:  pluginName,
		SourceID:      c.ID,
		Command:       c.Command,
		Path:          c.Path,
		Title:         c.Title,
		Description:   c.Description,
		TargetClients: c.TargetClients,
		Priority:      priority,
		Tags:          c.Tags,
	}
}

// sortWarnings returns a deterministic ordering for AggregationWarning
// slices. The keys are in the order most useful for log scrapers:
// machine-readable code first, then the references and key, then the
// human message as a tiebreaker (in the unlikely event two warnings
// share all four other fields).
func sortWarnings(in []AggregationWarning) []AggregationWarning {
	if len(in) == 0 {
		return nil
	}
	out := make([]AggregationWarning, len(in))
	copy(out, in)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Code != out[j].Code {
			return out[i].Code < out[j].Code
		}
		if out[i].TargetRef != out[j].TargetRef {
			return out[i].TargetRef < out[j].TargetRef
		}
		if out[i].SourceRef != out[j].SourceRef {
			return out[i].SourceRef < out[j].SourceRef
		}
		if out[i].InstallKey != out[j].InstallKey {
			return out[i].InstallKey < out[j].InstallKey
		}
		return out[i].Message < out[j].Message
	})
	return out
}

// containsRef is a tiny helper to test override-list membership.
func containsRef(refs []string, want string) bool {
	for _, r := range refs {
		if r == want {
			return true
		}
	}
	return false
}

// isTombstoned wraps the map-membership check for readability.
func isTombstoned(tombstones map[string]struct{}, ref string) bool {
	_, ok := tombstones[ref]
	return ok
}
