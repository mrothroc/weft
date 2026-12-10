//go:build darwin || linux

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/internal/plugin"
)

type bundleChecksums struct {
	Checksums map[string]string `json:"checksums"`
	Manifest  string            `json:"manifest"`
}

type bundleValidation struct {
	Valid   bool   `json:"valid"`
	Reason  string `json:"reason,omitempty"`
	Digest  string `json:"digest,omitempty"`
	Version string `json:"version,omitempty"`
}

func bundleOperation(operation string, input io.Reader, output io.Writer) error {
	if operation == "bundle-reference" {
		reference, err := plugin.BundledPayloadReference("weft-local")
		if err != nil {
			return err
		}
		if reference.Name != "weft-local" {
			return errors.New("unexpected reference plugin identity")
		}
		return json.NewEncoder(output).Encode(reference)
	}
	raw, err := io.ReadAll(io.LimitReader(input, (2<<20)+1))
	if err != nil {
		return err
	}
	var request bundleChecksums
	if err := jsonstrict.Decode(raw, &request, jsonstrict.WithMaxBytes(2<<20)); err != nil {
		return err
	}
	result := validateBundleChecksums(request)
	return json.NewEncoder(output).Encode(result)
}

func validateBundleChecksums(request bundleChecksums) bundleValidation {
	manifestSHA := sha256.Sum256([]byte(request.Manifest))
	if request.Checksums["staged/weft-local/plugin.yaml"] != hex.EncodeToString(manifestSHA[:]) {
		return bundleValidation{Reason: "manifest-mismatch"}
	}
	digest, err := plugin.BundledChecksumDigest("weft-local", request.Checksums)
	if err != nil {
		return bundleValidation{Reason: "invalid-marker"}
	}
	manifest, err := plugin.ParseManifest([]byte(request.Manifest))
	if err != nil || manifest.Name != "weft-local" || manifest.Transport != "stdio" || manifest.Binary != "bin/weft-local" {
		return bundleValidation{Reason: "manifest-mismatch"}
	}
	return bundleValidation{Valid: true, Digest: digest, Version: manifest.Version}
}
