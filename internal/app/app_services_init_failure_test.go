package app

import (
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/pluginruntime"
	"wefthq.dev/weft/internal/process"
)

func TestInitServicesReturnsErrorWhenRuntimeGateInitializerFails(t *testing.T) {
	pluginName := "init-failure-gates-plugin"
	wantErr := errors.New("gate initializer failed")
	pluginruntime.RegisterGateRegistryInitializer(pluginName, func(*process.GateRegistry, string) error {
		return wantErr
	})

	err := initServicesWithEligiblePlugin(t, pluginName)
	assertInitServicesWrappedError(t, err, wantErr,
		"initialize plugin runtime gates",
		`init runtime gates for "init-failure-gates-plugin"`,
	)
}

func TestInitServicesReturnsErrorWhenRuntimePreconditionInitializerFails(t *testing.T) {
	pluginName := "init-failure-preconditions-plugin"
	wantErr := errors.New("precondition initializer failed")
	pluginruntime.RegisterPreconditionRegistryInitializer(pluginName, func(*process.PreconditionRegistry, pluginruntime.PreconditionConfig) error {
		return wantErr
	})

	err := initServicesWithEligiblePlugin(t, pluginName)
	assertInitServicesWrappedError(t, err, wantErr,
		"initialize plugin runtime preconditions",
		`init runtime preconditions for "init-failure-preconditions-plugin"`,
	)
}

func TestInitServicesReturnsErrorWhenLocalGateInitializerFails(t *testing.T) {
	pluginName := "init-failure-local-gates-plugin"
	wantErr := errors.New("local gate initializer failed")
	pluginruntime.RegisterLocalGateInitializer(pluginName, func(pluginruntime.LocalGateConfig) (process.LocalGateFunc, error) {
		return nil, wantErr
	})

	err := initServicesWithEligiblePlugin(t, pluginName)
	assertInitServicesWrappedError(t, err, wantErr,
		"initialize plugin local gates",
		`init local gates for "init-failure-local-gates-plugin"`,
	)
}

func initServicesWithEligiblePlugin(t *testing.T, pluginName string) error {
	t.Helper()
	isolateAppProcessDiscovery(t)

	projectRoot := t.TempDir()

	pluginMgr := plugin.NewPluginManager()
	loadAppTestPatternPlugin(t, pluginMgr, pluginName)

	componentRouter := plugin.NewComponentRouter(pluginMgr)
	_, err := initServices(
		projectRoot,
		&config.Config{},
		pluginMgr,
		componentRouter,
		discoverAppTestProvider(t, projectRoot), nil,
	)
	return err
}

func assertInitServicesWrappedError(t *testing.T, err, wantErr error, snippets ...string) {
	t.Helper()

	if err == nil {
		t.Fatal("initServices returned nil error")
	}
	if !errors.Is(err, wantErr) {
		t.Fatalf("initServices error = %v, want errors.Is(..., %v)", err, wantErr)
	}
	for _, snippet := range snippets {
		if !strings.Contains(err.Error(), snippet) {
			t.Fatalf("initServices error = %v, want substring %q", err, snippet)
		}
	}
}
