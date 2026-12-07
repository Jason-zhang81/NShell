//go:build !windows

package app

import "syscall"

// freeDiskSpace returns the bytes available on the volume holding dir.
func freeDiskSpace(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return st.Bavail * uint64(st.Bsize), nil
}
