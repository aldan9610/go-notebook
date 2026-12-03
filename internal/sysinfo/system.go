// Package sysinfo describes the server the notebook runs on.
package sysinfo

import (
	"os"
	"os/user"
	"runtime"

	"github.com/aldan9610/go-notebook/internal/filesrv"
)

// Info is the identity and capacity of the server.
type Info struct {
	Hostname string             `json:"hostname"`
	OS       string             `json:"os"`
	Arch     string             `json:"arch"`
	CPUs     int                `json:"cpus"`
	User     string             `json:"user"`
	Home     string             `json:"home"`
	Cwd      string             `json:"cwd"`
	Disk     *filesrv.DiskUsage `json:"disk,omitempty"`
	Files    *filesScope        `json:"files"`
}

type filesScope struct {
	Root   string `json:"root"`
	Jailed bool   `json:"jailed"`
}

// Collect gathers the server information; disk usage is measured on the
// filesystem holding diskPath. The file explorer scope describes which
// part of the filesystem the browser can reach.
func Collect(diskPath string, filesRoot string, filesJailed bool) Info {
	hostname, _ := os.Hostname()
	return Info{
		Hostname: hostname,
		OS:       filesrv.OSPrettyName(),
		Arch:     runtime.GOOS + "/" + runtime.GOARCH,
		CPUs:     runtime.NumCPU(),
		User:     username(),
		Home:     filesrv.Home(),
		Cwd:      filesrv.Cwd(),
		Disk:     diskUsage(diskPath),
		Files:    &filesScope{Root: filesRoot, Jailed: filesJailed},
	}
}

func diskUsage(path string) *filesrv.DiskUsage {
	du, err := filesrv.DiskUsageOf(path)
	if err != nil {
		return nil
	}
	return du
}

func username() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	for _, key := range []string{"USER", "USERNAME", "LOGNAME"} {
		if v := os.Getenv(key); v != "" {
			return v
		}
	}
	return "desconocido"
}
