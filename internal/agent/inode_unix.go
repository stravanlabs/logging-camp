//go:build unix

package agent

import (
	"os"
	"syscall"
)

// inode identifies a file across renames, which is how rotation shows up.
func inode(fi os.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Ino)
	}
	return 0
}
