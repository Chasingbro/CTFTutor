//go:build !windows

package evidence

import "os"

// syncDir flushes the directory entry created by the rename so it survives a
// crash. Only POSIX filesystems support fsync on a directory handle.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
