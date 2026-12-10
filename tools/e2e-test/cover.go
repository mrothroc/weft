package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"wefthq.dev/weft/internal/storepaths"
)

func mergeProfiles(output string, paths []string) error {
	var body strings.Builder
	mode := ""
	for _, path := range paths {
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		header, rest, ok := strings.Cut(string(b), "\n")
		if !ok || !strings.HasPrefix(header, "mode: ") {
			return fmt.Errorf("invalid coverage profile %s", path)
		}
		if mode == "" {
			mode = header
		} else if header != mode {
			return fmt.Errorf("coverage mode mismatch")
		}
		body.WriteString(rest)
	}
	if mode == "" {
		return fmt.Errorf("no coverage profiles")
	}
	return writeCoverageOutput(output, []byte(mode+"\n"+body.String()), 0600)
}

func writeCoverageOutput(path string, data []byte, mode os.FileMode) (result error) {
	checked, err := storepaths.RefuseProtectedDestination(path, nil, nil)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, checked.Close()) }()

	flags := os.O_RDWR
	if checked.Fresh() {
		flags |= os.O_CREATE | os.O_EXCL
	}
	file, err := checked.Root.OpenFile(checked.Name, flags, mode)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, file.Close()) }()
	if err = checked.VerifyFile(file); err != nil {
		return err
	}
	if err = file.Truncate(0); err != nil {
		return err
	}
	_, err = file.Write(data)
	return err
}
