package transport

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestManifestJSONRoundTrip(t *testing.T) {
	original := Manifest{
		Name:            "sample",
		Version:         "v1.2.3",
		ProtocolVersion: ProtocolVersion,
		Transport:       TransportStdio,
		Binary:          "./sample",
		Endpoint:        "http://127.0.0.1:8080",
		Components:      []string{"gates", "storage"},
	}

	data, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}
	var got Manifest
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}
	if !reflect.DeepEqual(got, original) {
		t.Fatalf("round trip mismatch\ngot:  %#v\nwant: %#v", got, original)
	}
}

func TestManifestValidate_HappyPath_Stdio(t *testing.T) {
	m := Manifest{Name: "sample", Version: "v1.0.0", Transport: TransportStdio, Binary: "./sample"}
	if err := m.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
}

func TestManifestValidate_HappyPath_HTTP(t *testing.T) {
	m := Manifest{Name: "sample", Version: "v1.0.0", Transport: TransportHTTP, Endpoint: "http://127.0.0.1:8080"}
	if err := m.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
}

func TestManifestValidate_EmptyName(t *testing.T) {
	m := Manifest{Version: "v1.0.0", Transport: TransportStdio, Binary: "./sample"}
	if err := m.Validate(); err == nil {
		t.Fatal("Validate() error = nil, want non-nil")
	}
}

func TestManifestValidate_EmptyVersion(t *testing.T) {
	m := Manifest{Name: "sample", Transport: TransportStdio, Binary: "./sample"}
	if err := m.Validate(); err == nil {
		t.Fatal("Validate() error = nil, want non-nil")
	}
}

func TestManifestValidate_StdioWithoutBinary(t *testing.T) {
	m := Manifest{Name: "sample", Version: "v1.0.0", Transport: TransportStdio}
	if err := m.Validate(); err == nil {
		t.Fatal("Validate() error = nil, want non-nil")
	}
}

func TestManifestValidate_HTTPWithoutEndpoint(t *testing.T) {
	m := Manifest{Name: "sample", Version: "v1.0.0", Transport: TransportHTTP}
	if err := m.Validate(); err == nil {
		t.Fatal("Validate() error = nil, want non-nil")
	}
}

func TestManifestValidate_UnknownTransport(t *testing.T) {
	m := Manifest{Name: "sample", Version: "v1.0.0", Transport: TransportKind("foo"), Binary: "./sample"}
	if err := m.Validate(); err == nil {
		t.Fatal("Validate() error = nil, want non-nil")
	}
}
