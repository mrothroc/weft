package runtimeinit

import (
	"context"

	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/internal/pluginruntime"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/plugins/weft-local/runtimegates"
)

func initLocalGates(cfg pluginruntime.LocalGateConfig) (process.LocalGateFunc, error) {
	verifyRunner := runtimegates.NewVerificationGateRunner(cfg.ProjectRoot)
	acceptanceRunner := runtimegates.NewAcceptanceCheckGateRunner(cfg.ProjectRoot)
	if shouldEnableStochasticACVerifier(cfg.ProcessDefinition) {
		acceptanceRunner = acceptanceRunner.WithStochasticVerifier(runtimegates.NewStochasticACVerifier(cfg.StochasticVerifierRouter))
	}
	return chainLocalGateFuncs(
		verifyRunner.AsLocalGateFunc(),
		acceptanceRunner.AsLocalGateFunc(),
	), nil
}

func shouldEnableStochasticACVerifier(def *process.ProcessDefinition) bool {
	if def == nil || def.Gates == nil {
		return false
	}
	gc, ok := def.Gates["acceptance_check"]
	if !ok {
		return false
	}
	return len(gc.Stochastic) > 0
}

func chainLocalGateFuncs(fns ...process.LocalGateFunc) process.LocalGateFunc {
	return func(ctx context.Context, gateName string, artifact any) (*coreresult.Result, bool, error) {
		for _, fn := range fns {
			if fn == nil {
				continue
			}
			res, handled, err := fn(ctx, gateName, artifact)
			if handled || err != nil {
				return res, handled, err
			}
		}
		return nil, false, nil
	}
}
