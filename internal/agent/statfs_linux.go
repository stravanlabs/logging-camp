package agent

import "syscall"

func statfs(path string) (diskUsage, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return diskUsage{}, err
	}
	bs := float64(st.Bsize)
	return diskUsage{
		total:      float64(st.Blocks) * bs,
		used:       float64(st.Blocks-st.Bfree) * bs,
		avail:      float64(st.Bavail) * bs,
		inodes:     float64(st.Files),
		inodesUsed: float64(st.Files - st.Ffree),
	}, nil
}
