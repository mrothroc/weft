package cliexec

import (
	"path/filepath"
	"strconv"
	"strings"
)

// Diagnostic identifies an adapter without exposing its configured executable.
// Error changes presentation only; callers can still inspect the original cause.
type Diagnostic struct {
	Identity string
	binary   string
}

// NewDiagnostic prefers the adapter kind and falls back to the executable basename.
func NewDiagnostic(adapterKind, binary string) Diagnostic {
	identity := adapterKind
	if identity == "" {
		identity = binary
	}
	identity = filepath.Base(identity)
	if identity == "" || identity == "." || identity == ".." || identity == string(filepath.Separator) {
		identity = "cli"
	}
	return Diagnostic{Identity: identity, binary: binary}
}

// Error renders known executable paths safely without changing the error chain.
func (d Diagnostic) Error(err error) error {
	if err == nil {
		return nil
	}
	text := err.Error()
	if filepath.IsAbs(d.binary) {
		escaped := strconv.Quote(d.binary)
		text = strings.ReplaceAll(text, escaped[1:len(escaped)-1], d.Identity)
		text = strings.ReplaceAll(text, d.binary, d.Identity)
	}
	if text == err.Error() {
		return err
	}
	return &diagnosticError{text: text, cause: err}
}

type diagnosticError struct {
	text  string
	cause error
}

func (e *diagnosticError) Error() string { return e.text }
func (e *diagnosticError) Unwrap() error { return e.cause }
