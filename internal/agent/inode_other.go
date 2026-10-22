//go:build !unix

package agent

import "os"

// inode is unavailable here, so rotation is noticed by truncation only.
func inode(os.FileInfo) uint64 { return 0 }
