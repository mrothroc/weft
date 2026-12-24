package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

// TaskWorkflowRefusal carries only the public provider verdict.
type TaskWorkflowRefusal struct{ reason, remedy string }

func (e *TaskWorkflowRefusal) Error() string      { return e.reason + ": " + e.remedy }
func (e *TaskWorkflowRefusal) Reason() string     { return e.reason }
func (e *TaskWorkflowRefusal) Remedy() string     { return e.remedy }
func (e *TaskWorkflowRefusal) Diagnostic() string { return e.Error() }

func validationUnavailable(owner string) error {
	return &TaskWorkflowRefusal{"workflow_validation_unavailable", fmt.Sprintf("Cannot validate stored-task workflows on %q. Check the storage provider installation and version, then retry.", owner)}
}

// InspectTaskWorkflow starts only the selected storage owner and supplies no
// credentials or task data. The provider validates the caller's snapshot.
func InspectTaskWorkflow(ctx context.Context, root string, inventory []DiscoveredPlugin, disabled map[string]struct{}, name, yaml string) (checked bool, err error) {
	owner := ProjectedPublicationOwners(inventory, disabled)["storage"]
	for _, dp := range inventory {
		if dp.Manifest == nil || dp.Manifest.Name != owner || !componentDeclaresCapability(dp.Manifest.Components.Get("storage"), daemonproto.TaskWorkflowCapability) {
			continue
		}
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		pm := NewPluginManager()
		defer func() { err = errors.Join(err, closeInspectionManager(pm)) }()
		env := BuildPluginEnvironment(root, "", "{}", nil, CredentialEnvKeys(), dp.Manifest)
		dp.Env, dp.BlockedEnv = env.Env, append(env.BlockedEnv, CredentialEnvKeys()...)
		if err := pm.LoadSubset([]DiscoveredPlugin{dp}, inventory); err != nil {
			return false, validationUnavailable(owner)
		}
		if _, err := pm.reconcileSubset(ctx, coreplugin.ConfigSnapshot{}, []string{"storage"}); err != nil {
			return false, validationUnavailable(owner)
		}
		router := NewComponentRouter(pm)
		if router.StorageProviderName() != owner {
			return false, validationUnavailable(owner)
		}
		return true, router.ValidateTaskWorkflow(ctx, name, yaml)
	}
	return false, nil
}

func (r *ComponentRouter) ValidateTaskWorkflow(ctx context.Context, name, yaml string) error {
	if r == nil || r.manager == nil {
		return noActiveComponentProvider("storage")
	}
	const method = daemonproto.MethodValidateTaskWorkflow
	if err := r.ValidateBindings(method); err != nil {
		return err
	}
	b := r.Binding("storage")
	if err := b.Validate(); err != nil {
		return validationUnavailable(b.Preferred)
	}
	for _, capability := range b.Capabilities {
		if capability.Name != daemonproto.TaskWorkflowCapability {
			continue
		}
		raw, err := json.Marshal(daemonproto.TaskWorkflowRequest{Version: 1, Process: name, YAML: yaml})
		if err != nil {
			return err
		}
		pinned := NewPinnedComponentRouter(NewComponentRouter(r.Manager()), []ComponentBinding{b}, r.ValidateBindings)
		resp, err := pinned.RouteStorage(ctx, &Request{Type: TypeRequest, Component: "storage", RequestID: uuid.NewString(), Method: method, Params: raw})
		if errors.Is(ctx.Err(), context.Canceled) {
			return ctx.Err()
		}
		if IsDaemonRestartRequired(err) {
			return err
		}
		if err != nil || ctx.Err() != nil || resp == nil || resp.Error != nil {
			return validationUnavailable(b.Owner)
		}
		result, err := daemonproto.DecodeTaskWorkflowResult(resp.Result, name)
		if err != nil {
			return validationUnavailable(b.Owner)
		}
		if result.Verdict == "incompatible" {
			return &TaskWorkflowRefusal{result.Reason, fmt.Sprintf("Workflow %q is unusable for stored tasks on %s: %s. Run weft workflow show again.", name, b.Owner, result.Remedy)}
		}
		return nil
	}
	return nil
}
