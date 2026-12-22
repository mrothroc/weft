package daemonproto

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"testing"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/transport"
)

func TestPoolOptionsResolverStrictWire(t *testing.T) {
	const caller = `{"a":"","b":" x "}`
	request := func(obj string) string { return `{"version":1,"mode":"poll","provider_options":` + obj + `}` }
	reply := func(obj string) string { return `{"version":1,"provider_options":` + obj + `}` }
	p, err := DecodeResolvePoolOptionsParams([]byte(request(caller)))
	if err != nil || p.Mode != "poll" || p.ProviderOptions["b"] != " x " {
		t.Fatal("valid caller refused or changed")
	}
	before := maps.Clone(p.ProviderOptions)
	for _, mode := range []string{`""`, `"POLL"`, `"poll "`, `"other"`, `null`, `1`} {
		if _, err := DecodeResolvePoolOptionsParams([]byte(strings.Replace(request(caller), `"poll"`, mode, 1))); err == nil {
			t.Errorf("accepted mode %s", mode)
		}
	}
	for _, edit := range [][2]string{
		{`"version":1,`, ""}, {`"version":1`, `"version":2`}, {`"version":1`, `"version":"1"`}, {`"version":1`, `"version":1.0`},
		{`"version"`, `"Version"`}, {`"version"`, `"extra":1,"version"`}, {`"version"`, `"version":1,"version"`},
		{`"provider_options"`, `"Provider_options"`}, {`" x "`, `null`}, {`" x "`, `false`}, {`" x "`, `3`}, {`" x "`, `[]`}, {`" x "`, `{}`},
		{caller, `null`}, {caller, `[]`}, {caller, `"str"`}, {caller, "{\"\xff\":\"\"}"},
		{`"a":`, `"a":"","a":`}, {`"a":`, `"\u0041":"","a":`}, {`"a":`, `"K":"","K":"","a":`}, {`"a":`, `"":"","a":`},
		{`}}`, `}} {}`},
	} {
		change := func(s string) []byte { return []byte(strings.Replace(s, edit[0], edit[1], 1)) }
		if got, err := DecodeResolvePoolOptionsParams(change(request(caller))); err == nil || got.ProviderOptions != nil {
			t.Errorf("request accepted %q", edit)
		}
		if got, err := DecodeResolvePoolOptionsResult(change(reply(caller)), p); err == nil || got.ProviderOptions != nil {
			t.Errorf("result accepted %q", edit)
		}
	}
	for _, s := range []string{`{}`, `null`, `{"version":1,"mode":"poll"}`, reply(caller)} {
		if _, err := DecodeResolvePoolOptionsParams([]byte(s)); err == nil {
			t.Errorf("accepted incomplete %s", s)
		}
	}
	for _, s := range []string{request(caller), `{"version":1}`, reply(`{"b":" x "}`), reply(`{"A":"","b":" x "}`), reply(`{"a":"changed","b":" x "}`), reply(`{"a":"","b":"x"}`)} {
		if _, err := DecodeResolvePoolOptionsResult([]byte(s), p); err == nil {
			t.Errorf("accepted %s", s)
		}
	}
	for _, bad := range []ResolvePoolOptionsParams{{2, "poll", before}, {1, "other", before}, {1, "poll", nil}} {
		if _, err := DecodeResolvePoolOptionsResult([]byte(reply(caller)), bad); err == nil {
			t.Error("accepted invalid expectation")
		}
	}
	for _, key := range []string{"", "\xff", strings.Repeat("x", 129)} {
		bad := ResolvePoolOptionsParams{1, "poll", map[string]string{key: ""}}
		if _, err := DecodeResolvePoolOptionsResult([]byte(reply(caller)), bad); err == nil {
			t.Error("accepted invalid caller key")
		}
	}
	for _, obj := range []string{caller, `{"new":"😃","b":" x ","a":""}`} {
		r, err := DecodeResolvePoolOptionsResult([]byte(reply(obj)), p)
		if err != nil {
			t.Fatal(err)
		}
		r.ProviderOptions["a"] = "mutation"
	}
	if !maps.Equal(before, p.ProviderOptions) {
		t.Error("modified caller")
	}
}

func TestPoolOptionsBounds(t *testing.T) {
	encode := func(opts map[string]string) string {
		raw, err := json.Marshal(opts)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	one := func(k, v string) string { return encode(map[string]string{k: v}) }
	opts := map[string]string{}
	for i := 0; i < 64; i++ {
		opts[fmt.Sprint(i)] = ""
	}
	for i := 0; i < 3; i++ {
		opts[fmt.Sprint(i)] = strings.Repeat("x", 16384)
	}
	opts["3"] = strings.Repeat("x", 65536-len(encode(opts)))
	limit := encode(opts)
	if len(limit) != 65536 {
		t.Fatal("fixture size")
	}
	opts["3"] += "x"
	over := encode(opts)
	clear(opts)
	for i := 0; i < 65; i++ {
		opts[fmt.Sprint(i)] = ""
	}
	for _, tc := range []struct {
		name, obj string
		valid     bool
	}{
		{"empty", "{}", true}, {"key", one(strings.Repeat("é", 64), ""), true}, {"long_key", one(strings.Repeat("é", 64)+"x", ""), false},
		{"value", one("a", strings.Repeat("x", 16384)), true}, {"long_value", one("a", strings.Repeat("x", 16385)), false},
		{"limit", limit, true}, {"combined", over, false}, {"count", encode(opts), false},
		{"escaped", `{"a":"` + strings.Repeat(`\u0061`, 11000) + `"}`, false}, {"encoded", `{"a":"` + strings.Repeat("<", 11000) + `"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DecodeResolvePoolOptionsParams([]byte(`{"version":1,"mode":"push","provider_options":` + tc.obj + `}`))
			if (err == nil) != tc.valid {
				t.Errorf("request error %v", err)
			}
			_, err = DecodeResolvePoolOptionsResult([]byte(`{"version":1,"provider_options":`+tc.obj+`}`), ResolvePoolOptionsParams{1, "push", map[string]string{}})
			if (err == nil) != tc.valid {
				t.Errorf("result error %v", err)
			}
		})
	}
}

func TestPoolOptionsRefusal(t *testing.T) {
	ingress := func(details string) *transport.ProtocolError {
		raw := []byte(`{"type":"response","request_id":"r","error":{"code":"INVALID_PARAMS","message":"pool options refused","details":` + details + `}}`)
		var response transport.Response
		if err := json.Unmarshal(raw, &response); err != nil {
			t.Fatal(err)
		}
		original := response.Error
		original.CaptureResponseErrorWire(raw, "r")
		safe := &transport.ProtocolError{Code: original.Code, Message: original.Message, Details: original.Details}
		original.CopyValidatedErrorEvidence(safe, func(raw []byte, id string) bool {
			var r transport.Response
			return jsonstrict.Decode(raw, &r) == nil && r.RequestID == id && r.Type == transport.TypeResponse && r.Error != nil && r.Result == nil
		})
		return safe
	}
	reject := func(pe *transport.ProtocolError) {
		t.Helper()
		if got, err := DecodeResolvePoolOptionsRefusal(pe); err == nil || got != (ResolvePoolOptionsRefusal{}) || strings.Contains(err.Error(), "canary") {
			t.Error("unsafe refusal accepted or echoed")
		}
	}
	reject(nil)
	for _, reason := range []string{"missing", "invalid", "config_unavailable", "incompatible", "shape", "size"} {
		pe, err := EncodeResolvePoolOptionsRefusal(reason)
		if err != nil {
			t.Fatal(err)
		}
		reject(pe)
		details, err := json.Marshal(pe.Details)
		if err != nil {
			t.Fatal(err)
		}
		safe := ingress(string(details))
		if got, err := DecodeResolvePoolOptionsRefusal(safe); err != nil || got.Reason != reason || got.ErrorKind != "provider_options_invalid" {
			t.Fatal("refusal failed")
		}
		safe.Details["reason"] = "missing"
		if reason != "missing" {
			reject(safe)
		}
	}
	const prefix = `{"error_kind":"provider_options_invalid",`
	for _, suffix := range []string{
		`"reason":"` + strings.Repeat("x", 4096) + `"}`,
		`"reason":"invalid\n"}`, `"reason":"../missing"}`,
		`"reason":"canary"}`, `"reason":1}`, `"reason":null}`, `"Reason":"missing"}`, `"reason":"missing","other":"canary"}`, `"reason":"missing","reason":"missing"}`, `"reason":"missing","Reason":"missing"}`} {
		reject(ingress(prefix + suffix))
	}
	reject(ingress(`{"error_kind":"other","reason":"missing"}`))
	bad := ingress(prefix + `"reason":"missing"}`)
	bad.Message = "canary"
	reject(bad)
	bad.Message = poolOptionsMessage
	bad.Code = "OTHER"
	reject(bad)
}

func TestPoolOptionsNoEcho(t *testing.T) {
	var first string
	for _, secret := range []string{"private_canary", "another_canary"} {
		if pe, err := EncodeResolvePoolOptionsRefusal(secret); err == nil || pe != nil || strings.Contains(err.Error(), secret) {
			t.Fatal("accepted private reason")
		}
		raw := []byte(`{"version":1,"mode":"push","provider_options":{"key_canary":"` + secret + `","bad":null}}`)
		p, err := DecodeResolvePoolOptionsParams(raw)
		if err == nil || p.ProviderOptions != nil || strings.Contains(err.Error(), "canary") {
			t.Fatal("unsafe request diagnostic")
		}
		diagnostic, marshalErr := json.Marshal(err)
		if marshalErr != nil || strings.Contains(string(diagnostic), "canary") {
			t.Fatal("decoder retained caller data")
		}
		pe, err := EncodeResolvePoolOptionsRefusal(PoolOptionsShape)
		if err != nil {
			t.Fatal(err)
		}
		frame, err := json.Marshal(transport.Response{Type: transport.TypeResponse, RequestID: "r", Error: pe})
		if err != nil || strings.Contains(string(frame), "canary") || first != "" && first != string(frame) {
			t.Fatal("refusal depends on caller data")
		}
		first = string(frame)
	}
}
