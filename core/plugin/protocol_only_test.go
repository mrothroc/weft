package plugin

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestProtocolOnlyComponentValue(t *testing.T) {
	for _, tc := range []struct {
		name, jsonFields, yamlFields string
		want, invalid                bool
	}{
		{name: "omitted"},
		{name: "false", jsonFields: `,"protocol_only":false`, yamlFields: ", protocol_only: false"},
		{name: "true", jsonFields: `,"protocol_only":true`, yamlFields: ", protocol_only: true", want: true},
		{name: "null", jsonFields: `,"protocol_only":null`, yamlFields: ", protocol_only: null", invalid: true},
		{name: "string", jsonFields: `,"protocol_only":"true"`, yamlFields: `, protocol_only: "true"`, invalid: true},
		{name: "non-boolean scalar", jsonFields: `,"protocol_only":1`, yamlFields: ", protocol_only: yes", invalid: true},
		{name: "duplicate", jsonFields: `,"protocol_only":true,"protocol_only":false`, yamlFields: ", protocol_only: true, protocol_only: false", invalid: true},
		{name: "duplicate alias", jsonFields: `,"protocol_only":true,"PROTOCOL_ONLY":false`, yamlFields: ", protocol_only: true, protocol_only: true", invalid: true},
	} {
		for _, format := range []string{"json", "yaml"} {
			t.Run(tc.name+"/"+format, func(t *testing.T) {
				var components ComponentMap
				var err error
				if format == "json" {
					err = json.Unmarshal(fmt.Appendf(nil, `{"example_future":{"enabled":true%s}}`, tc.jsonFields), &components)
				} else {
					err = yaml.Unmarshal(fmt.Appendf(nil, "example_future: {enabled: true%s}", tc.yamlFields), &components)
				}
				if tc.invalid {
					if err == nil || !strings.Contains(err.Error(), "protocol_only") {
						t.Fatalf("invalid protocol_only accepted or misdiagnosed: %v", err)
					}
				} else if err != nil || components.Get("example_future").ProtocolOnly != tc.want {
					t.Fatalf("component = %+v, err = %v", components.Get("example_future"), err)
				}
			})
		}
	}
}
