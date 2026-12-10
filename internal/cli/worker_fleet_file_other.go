//go:build !unix

package cli

import "os"

func openFleetFile(string, bool) (*os.File, error) { return nil, errFleetConfig }
