// Package record publishes private landing records by atomic replacement.
package record

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
)

func Save(dir *os.Root, name, tempPrefix string, data []byte) error {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return err
	}
	temp := tempPrefix + hex.EncodeToString(id[:])
	file, err := dir.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Remove(temp) }()
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	if err = dir.Rename(temp, name); err != nil {
		return err
	}
	return Sync(dir)
}

func Sync(dir *os.Root) error {
	fd, err := dir.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(fd.Sync(), fd.Close())
}
