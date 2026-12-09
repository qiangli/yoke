// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package bus

import (
	"os"
	"path/filepath"
)

// writeFileAtomic writes data to path through a uniquely named temp file in
// the same directory, then renames it into place. A fixed "path.tmp" let two
// concurrent bashy processes (today and its background refresh both running
// bashy inbox, 2026-12-08) rename each other's temp file away.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Chmod(perm); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
