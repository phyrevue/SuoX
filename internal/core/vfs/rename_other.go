//go:build !linux

package vfs

func renameNoReplaceNative(oldPath, newPath string) (handled bool, err error) {
	return false, nil
}
