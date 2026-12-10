package process

import (
	_ "embed"
)

//go:embed testdata/software-engineering.yaml
var softwareEngineeringYAMLBytes []byte

// softwareEngineeringProcessYAML returns the raw bytes of the
// software-engineering process definition. Loaded from testdata at build time
// via go:embed so no plugin package import is needed.
func softwareEngineeringProcessYAML() []byte {
	return softwareEngineeringYAMLBytes
}
