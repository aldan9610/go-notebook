//go:build !windows

package filesrv

import (
	"os"
	"runtime"
	"strings"

	"golang.org/x/sys/unix"
)

// DiskUsage holds the capacity of a filesystem.
type DiskUsage struct {
	Total uint64 `json:"total"`
	Used  uint64 `json:"used"`
	Free  uint64 `json:"free"`
}

// DiskUsageOf returns the capacity of the filesystem holding path.
// Used counts the blocks allocated to data (Total-Bavail includes the
// root-reserved blocks, so Used+Free adds up to exactly Total and the
// usage percentage never exceeds 100%).
func DiskUsageOf(path string) (*DiskUsage, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return nil, err
	}
	bsize := uint64(st.Bsize)
	total := st.Blocks * bsize
	free := st.Bavail * bsize
	return &DiskUsage{Total: total, Used: total - free, Free: free}, nil
}

// osPrettyName returns the human readable distribution name on Linux
// ("Ubuntu 22.04.3 LTS") or the Go OS name elsewhere.
func OSPrettyName() string {
	if runtime.GOOS != "linux" {
		return runtime.GOOS
	}
	data, err := os.ReadFile("/etc/os-release")
	if err != nil {
		return "linux"
	}
	for _, line := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(line, "PRETTY_NAME="); ok {
			return strings.Trim(v, `"`)
		}
	}
	return "linux"
}
