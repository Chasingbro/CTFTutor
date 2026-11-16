//go:build windows

package evidence

// syncDir is a no-op on Windows: FlushFileBuffers on a directory handle fails
// with ERROR_ACCESS_DENIED. The blob content itself is already flushed before
// the rename, so only directory-entry durability is lost on a crash.
func syncDir(dir string) error { return nil }
