package dispatch

import (
	"maps"
	"reflect"
	"slices"
	"strings"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/dispatchoptions"
)

// Reserve wire names at initialization, including names of fields that can
// be absent in a given dispatch.
var uploadReservedKeys = func() []string {
	keys := []string{daemonproto.PlacementLabelProjectRoot, daemonproto.PlacementLabelDispatchMode, WorkSessionExtraKey, "object_path", "sha256"}
	for _, declaration := range []reflect.Type{
		reflect.TypeFor[EnqueueRequest](),
		reflect.TypeFor[daemonproto.EnqueueContract](),
		reflect.TypeFor[WorkflowEnqueueSpec](),
		reflect.TypeFor[executor.RunAdmission](),
		reflect.TypeFor[daemonproto.EnqueueParams](),
		reflect.TypeFor[daemonproto.DispatchLifecycleBinding](),
	} {
		keys = append(keys, jsonstrict.KeysOf(declaration)...)
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}()

func mergeWorkspaceProviderOptions(caller, uploaded map[string]string) (map[string]string, error) {
	if len(uploaded) == 0 {
		return caller, nil
	}
	if err := dispatchoptions.Validate(uploaded); err != nil {
		return nil, err
	}
	merged := make(map[string]string, len(caller)+len(uploaded))
	maps.Copy(merged, caller)
	for key, value := range uploaded {
		if slices.ContainsFunc(uploadReservedKeys, func(reserved string) bool { return strings.EqualFold(key, reserved) }) {
			return nil, dispatchoptions.Refusal(dispatchoptions.ReservedKey)
		}
		for callerKey := range caller {
			if strings.EqualFold(key, callerKey) {
				return nil, dispatchoptions.Refusal(dispatchoptions.CallerCollision)
			}
		}
		merged[key] = value
	}
	if err := dispatchoptions.Validate(merged); err != nil {
		return nil, err
	}
	return merged, nil
}
