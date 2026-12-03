//go:build windows

package filesrv

import (
	"runtime"

	"golang.org/x/sys/windows"
)

// DiskUsage holds the capacity of a filesystem.
type DiskUsage struct {
	Total uint64 `json:"total"`
	Used  uint64 `json:"used"`
	Free  uint64 `json:"free"`
}

// DiskUsageOf returns the capacity of the volume holding path.
func DiskUsageOf(path string) (*DiskUsage, error) {
	var free, total, totalFree uint64
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	if err := windows.GetDiskFreeSpaceEx(p, &free, &total, &totalFree); err != nil {
		return nil, err
	}
	return &DiskUsage{Total: total, Used: total - totalFree, Free: free}, nil
}

// osPrettyName returns the OS name on Windows.
func OSPrettyName() string {
	return "Windows " + runtime.GOARCH
}
