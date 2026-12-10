package sqliteguard

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
)

var ErrSourceIdentityUnsupported = errors.New("native source identity is unsupported")

// FileIdentity identifies the actual regular file, independently of its content
// and spelling. Aliases share an identity; a replacement or clone does not.
// This is source inventory, not authentication or a database ownership check.
// Unsupported native identity evidence refuses instead of substituting a path.
func FileIdentity(path string) (string, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", ErrConflict
	}
	info, e := os.Stat(path)
	if e != nil {
		return "", e
	}
	if !info.Mode().IsRegular() {
		return "", ErrConflict
	}
	native := reflect.ValueOf(info.Sys())
	if native.Kind() == reflect.Pointer {
		if native.IsNil() {
			return "", ErrSourceIdentityUnsupported
		}
		native = native.Elem()
	}
	if native.Kind() != reflect.Struct {
		return "", ErrSourceIdentityUnsupported
	}
	device, ok := nativeIdentityNumber(native.FieldByName("Dev"))
	if !ok {
		return "", ErrSourceIdentityUnsupported
	}
	inode, ok := nativeIdentityNumber(native.FieldByName("Ino"))
	if !ok {
		return "", ErrSourceIdentityUnsupported
	}
	return "file:" + device + ":" + inode, nil
}
func nativeIdentityNumber(v reflect.Value) (string, bool) {
	if v.CanUint() {
		return strconv.FormatUint(v.Uint(), 16), true
	}
	if v.CanInt() {
		return strconv.FormatInt(v.Int(), 16), true
	}
	return "", false
}
