//go:build !darwin && !linux

package main

import "errors"

func fileStamp(string) (homeEntry, error) {
	return homeEntry{}, errors.New("home manifest unavailable on this platform")
}
