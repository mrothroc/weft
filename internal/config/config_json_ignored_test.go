package config

import (
	"reflect"
	"testing"
)

func TestDecodeHostConfigIgnoredField(t *testing.T) {
	for _, raw := range []string{`{"name":"updated","-":"overwrite"}`, `{"name":"updated","-":{"unexpected":true}}`} {
		cfg := struct {
			Name    string `json:"name"`
			Ignored string `json:"-"`
			Default string `json:"default"`
		}{Name: "before", Ignored: "preserve", Default: "inherited"}
		if err := decodeHostConfigValue([]byte(raw), reflect.ValueOf(&cfg).Elem()); err != nil {
			t.Fatalf("ignored field was decoded: %v", err)
		}
		if cfg.Name != "updated" || cfg.Ignored != "preserve" || cfg.Default != "inherited" {
			t.Fatalf("ignored/default fields changed: %+v", cfg)
		}
	}
}
