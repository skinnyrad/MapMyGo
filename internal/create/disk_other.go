//go:build !unix

package create

// freeBytes reports unknown free space on platforms without Statfs.
func freeBytes(dir string) int64 {
	return -1
}

// sameDisk assumes the directories share a disk, which is the safe estimate.
func sameDisk(a, b string) bool {
	return true
}
