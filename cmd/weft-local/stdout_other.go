//go:build !unix

package main

import "os"

func protocolStdout(file *os.File) (*os.File, func(), error) {
	return file, func() {}, nil
}
