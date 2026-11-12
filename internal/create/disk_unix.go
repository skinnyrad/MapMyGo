//go:build unix

package create

import "syscall"

// freeBytes returns the free space on the file system holding dir, or -1 when unknown.
func freeBytes(dir string) int64 {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return -1
	}
	return int64(st.Bavail) * int64(st.Bsize)
}

// sameDisk reports whether two directories are on the same file system. When
// either cannot be checked it says true, which makes the caller assume the
// space is shared.
func sameDisk(a, b string) bool {
	var sa, sb syscall.Statfs_t
	if syscall.Statfs(a, &sa) != nil || syscall.Statfs(b, &sb) != nil {
		return true
	}
	return sa.Fsid == sb.Fsid
}
