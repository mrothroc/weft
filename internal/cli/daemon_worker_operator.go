package cli

import (
	"context"
	"errors"
	"fmt"

	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
	workercred "wefthq.dev/weft/internal/worker"
)

var (
	operatorRegisterWorker          = routeOperatorRegisterWorker
	operatorMintCredential          = routeOperatorMintCredential
	operatorRevokeCredential        = routeOperatorRevokeCredential
	operatorListWorkers             = routeOperatorListWorkers
	operatorRefreshStoredCredential = routeOperatorRefreshStoredCredential
)

// routeOperatorRegisterWorker sends the selected scope alongside the worker
// identity so the provider registers the worker under the same scope that
// routeOperatorMintCredential mints into the credential.
func routeOperatorRegisterWorker(ctx context.Context, identity coreworker.WorkerIdentity, scopeID string) (string, error) {
	router, cleanup, err := newOneShotDaemonRouter(projectRoot(), "worker register", daemonproto.MethodWorkerRegister)
	if err != nil {
		return "", err
	}
	defer cleanup()

	var out coreworker.RegisterResponse
	if err := routeDaemonMethod(
		ctx,
		router,
		"worker-operator",
		daemonproto.MethodWorkerRegister,
		daemonproto.WorkerRegisterParams{Identity: identity, ScopeID: scopeID},
		&out,
		mapPluginOperatorWorkerError(daemonproto.MethodWorkerRegister),
	); err != nil {
		return "", err
	}
	if out.WorkerID == "" {
		return "", fmt.Errorf("%s failed: response missing worker_id", daemonproto.MethodWorkerRegister)
	}
	return out.WorkerID, nil
}

func routeOperatorMintCredential(ctx context.Context, workerID, scopeID string) (workercred.Credential, error) {
	router, cleanup, err := newOneShotDaemonRouter(projectRoot(), "worker credential mint", daemonproto.MethodWorkerMintCredential)
	if err != nil {
		return workercred.Credential{}, err
	}
	defer cleanup()

	var out daemonproto.WorkerMintCredentialResult
	if err := routeDaemonMethod(
		ctx,
		router,
		"worker-operator",
		daemonproto.MethodWorkerMintCredential,
		daemonproto.WorkerMintCredentialParams{WorkerID: workerID, ScopeID: scopeID},
		&out,
		mapPluginOperatorWorkerError(daemonproto.MethodWorkerMintCredential),
	); err != nil {
		return workercred.Credential{}, err
	}
	return out.Credential, nil
}

// routeOperatorRefreshStoredCredential rotates a STORED worker credential the
// operator loaded locally (a possibly-different worker_id + its refresh_token)
// by routing worker_refresh_stored over the cloud daemon plugin's stdio
// component. Unlike the daemon's runtime worker_refresh self-rotate, this is a
// side-effect-free operator op: the plugin does NOT mutate its held runtime
// credential. The host saves the returned rotated credential via the caller's
// workercred.Source.
func routeOperatorRefreshStoredCredential(ctx context.Context, credential workercred.Credential) (workercred.Credential, error) {
	router, cleanup, err := newOneShotDaemonRouter(projectRoot(), "worker credential refresh", daemonproto.MethodWorkerRefreshStored)
	if err != nil {
		return workercred.Credential{}, err
	}
	defer cleanup()

	var out daemonproto.WorkerRefreshStoredResult
	if err := routeDaemonMethod(
		ctx,
		router,
		"worker-operator",
		daemonproto.MethodWorkerRefreshStored,
		daemonproto.WorkerRefreshStoredParams{
			WorkerID:     credential.WorkerID,
			RefreshToken: credential.RefreshToken,
			ScopeID:      credential.GetScope(),
		},
		&out,
		mapPluginOperatorWorkerError(daemonproto.MethodWorkerRefreshStored),
	); err != nil {
		return workercred.Credential{}, err
	}
	return out.Credential, nil
}

func routeOperatorRevokeCredential(ctx context.Context, workerID string) error {
	router, cleanup, err := newOneShotDaemonRouter(projectRoot(), "worker credential revoke", daemonproto.MethodWorkerRevokeCredential)
	if err != nil {
		return err
	}
	defer cleanup()

	return routeDaemonMethod(
		ctx,
		router,
		"worker-operator",
		daemonproto.MethodWorkerRevokeCredential,
		daemonproto.WorkerRevokeCredentialParams{WorkerID: workerID},
		nil,
		mapPluginOperatorWorkerError(daemonproto.MethodWorkerRevokeCredential),
	)
}

func routeOperatorListWorkers(ctx context.Context) ([]daemonproto.WorkerListItem, error) {
	result, err := routeProcessDrainWorkerList(ctx, false)
	return result.Workers, err
}

func mapPluginOperatorWorkerError(method string) func(error) error {
	return func(err error) error {
		var pe *plugin.ProtocolError
		if errors.As(err, &pe) {
			return plugin.WithProtocolErrorText(pe, fmt.Sprintf("%s failed [%s]: %s", method, pe.Code, pe.Message))
		}
		return err
	}
}
