//go:build !unix

package create

// freeBytes reports unknown free space on platforms without Statfs.
func freeBytes(dir string) int64 {
	return -1
}
