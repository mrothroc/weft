package cli

import (
	"context"
	"encoding/json"
	"os"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/execproc"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/procidentity"
)

func newWorkerRecoverHoldProviderCommand() *cobra.Command {
	return newWorkerRecoverHoldCommand(workerRecoverHoldPorts{resolve: func(context.Context) (workerRecoverHoldPorts, func(), error) {
		if os.Getenv("WEFT_WORKER_CREDENTIAL") != "" {
			return workerRecoverHoldPorts{}, nil, holdCLIError(5, "process_hold_operator_required", "authenticated operator required for process recovery")
		}
		router, cleanup, err := newOneShotDaemonRouter(projectRoot(), "worker recover-hold", public.MethodWorkerProcessRecoveryApply)
		if err != nil {
			if refused := selectedStoreRefusal(err); refused != nil {
				return workerRecoverHoldPorts{}, nil, holdCLIError(1, "process_recovery_failed", refused.Error())
			}
			return workerRecoverHoldPorts{}, nil, holdCLIError(1, "process_recovery_failed", "cannot resolve process recovery provider")
		}
		call := func(ctx context.Context, method string, p, out any) error {
			if err := router.ValidateBindings("worker recover-hold"); err != nil {
				return err
			}
			return routeDaemonMethod(ctx, router, "worker-operator", method, p, out, func(err error) error { return err })
		}
		ports := workerRecoverHoldPorts{Binding: router.Binding("daemon"), Identity: procidentity.ProcessHostIdentity,
			List: func(ctx context.Context, p host.WorkerListParams) (host.WorkerListResult, error) {
				var raw json.RawMessage
				if err := call(ctx, host.MethodWorkerList, p, &raw); err != nil {
					return host.WorkerListResult{}, err
				}
				return host.DecodeWorkerListResultForRecovery(raw)
			},
			Apply: func(ctx context.Context, p public.WorkerProcessRecoveryApplyParams) (public.WorkerProcessRecoveryApplyResult, error) {
				raw, err := json.Marshal(p)
				if err != nil {
					return public.WorkerProcessRecoveryApplyResult{}, err
				}
				if _, err = public.DecodeWorkerProcessRecoveryApplyParams(raw); err != nil {
					return public.WorkerProcessRecoveryApplyResult{}, err
				}
				var response json.RawMessage
				if err = call(ctx, public.MethodWorkerProcessRecoveryApply, p, &response); err != nil {
					return public.WorkerProcessRecoveryApplyResult{}, err
				}
				return public.DecodeWorkerProcessRecoveryApplyResult(response)
			},
			Census: func(ctx context.Context, _ public.ProcessRecoveryRecord) ([]execproc.ProcessIdentity, error) {
				ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
				defer cancel()
				return (procidentity.ExecutionProbe{}).Census(ctx)
			},
		}
		return ports, cleanup, nil
	}})
}
