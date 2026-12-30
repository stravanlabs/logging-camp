//go:build !linux

package agent

import "errors"

// The agent targets Linux. Elsewhere it builds, but reports no disk usage.
func statfs(string) (diskUsage, error) {
	return diskUsage{}, errors.New("statfs: unsupported platform")
}
