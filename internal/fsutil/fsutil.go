// Package fsutil keeps the GUI's file API backed by MyGo-Helper.
package fsutil

import (
	"os"

	"github.com/YuanZhe-99/MyGo-Helper/fsutil"
)

// WriteFileAtomic replaces path with a synced temporary file.
func WriteFileAtomic(path string, data []byte, mode os.FileMode) error {
	return fsutil.WriteFileAtomic(path, data, mode)
}

// WriteJSON stores a private JSON document atomically.
func WriteJSON(path string, v any) error { return fsutil.WriteJSON(path, v) }

// ReadJSON leaves v untouched when path is absent.
func ReadJSON(path string, v any) (bool, error) { return fsutil.ReadJSON(path, v) }
