package plugin

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/storepaths"
)

func TestApplySelectedStoreReadPolicy(t *testing.T) {
	pm := NewPluginManager()
	rt := NewRecoverableTransport("unused", DefaultRecoveryConfig())
	preserved := map[string]string{"WEFT_WORKSPACE": "fixture", "WEFT_PLUGIN_CONFIG": "{}", "WEFT_WORKER_CREDENTIAL": "credential"}
	for key, value := range preserved {
		rt.SetEnv(key, value)
	}
	rt.transport = NewStdioTransport("unused")
	rt.transport.cmd = &exec.Cmd{Env: []string{}}
	for key, value := range preserved {
		rt.transport.SetEnv(key, value)
	}
	mp := &ManagedPlugin{Discovered: DiscoveredPlugin{Env: preserved}, Transport: rt}
	pm.plugins["fixture"] = mp
	for _, allow := range []bool{true, false} {
		ApplySelectedStoreReadPolicy(pm, storepaths.ReadPolicy{Path: "/selected/store", AllowEmptyWhenAbsent: true}, allow)
		want := "0"
		if allow {
			want = "1"
		}
		if mp.Discovered.Env["WEFT_DB"] != "/selected/store" || mp.Discovered.Env[StoreAbsentReadsEnvKey] != want {
			t.Fatalf("discovered env=%v", mp.Discovered.Env)
		}
		// The recoverable transport's saved environment must carry the same policy on restart.
		if rt.env["WEFT_DB"] != "/selected/store" || rt.env[StoreAbsentReadsEnvKey] != want {
			t.Fatalf("transport env=%v", rt.env)
		}
		rt.transport.mu.Lock()
		transportEnv := append([]string(nil), rt.transport.cmd.Env...)
		rt.transport.mu.Unlock()
		for key, value := range map[string]string{"WEFT_DB": "/selected/store", StoreAbsentReadsEnvKey: want} {
			found := false
			for _, entry := range transportEnv {
				if entry == key+"="+value {
					found = true
				}
			}
			if !found {
				t.Fatalf("running transport missing %s=%s: %v", key, value, transportEnv)
			}
		}
		for key, want := range map[string]string{"WEFT_WORKSPACE": "fixture", "WEFT_PLUGIN_CONFIG": "{}", "WEFT_WORKER_CREDENTIAL": "credential"} {
			if mp.Discovered.Env[key] != want || rt.env[key] != want {
				t.Fatalf("clobbered %s", key)
			}
		}
	}
}

func TestSelectedStoreReadPolicy_RefusalAndDecode(t *testing.T) {
	message := "selected \"quoted\" path; canonical Unicode café path\nnext step"
	pm := NewPluginManager()
	rt := NewRecoverableTransport("unused", DefaultRecoveryConfig())
	mp := &ManagedPlugin{Discovered: DiscoveredPlugin{}, Transport: rt}
	pm.plugins["fixture"] = mp
	ApplySelectedStoreReadPolicy(pm, storepaths.ReadPolicy{Path: "/selected", RefusalMessage: message}, true)
	value := mp.Discovered.Env[StoreAbsentReadsEnvKey]
	decoded, err := DecodeSelectedStoreReadPolicy(value)
	if err != nil || decoded.AllowEmpty || decoded.RefusalMessage != message || rt.env[StoreAbsentReadsEnvKey] != value {
		t.Fatalf("refusal propagation: %+v %v", decoded, err)
	}
	var wire map[string]any
	if err := json.Unmarshal([]byte(value), &wire); err != nil || wire["version"] != float64(1) {
		t.Fatalf("versioned JSON=%q err=%v", value, err)
	}
	for _, value := range []string{"", "0", "unexpected", "1"} {
		decoded, err := DecodeSelectedStoreReadPolicy(value)
		if err != nil || decoded.AllowEmpty != (value == "1") || decoded.RefusalMessage != "" {
			t.Fatalf("legacy decode %q=%+v %v", value, decoded, err)
		}
	}
	for _, value := range []string{`{broken`, `{"version":2,"refuse":"future"}`, `{"version":1,"refuse":""}`} {
		if _, err := DecodeSelectedStoreReadPolicy(value); err == nil || !strings.Contains(err.Error(), "invalid selected-store read policy") {
			t.Fatalf("malformed versioned policy accepted: %q %v", value, err)
		}
	}
}
