//go:build linux || darwin || freebsd

package observability

import (
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

func readProcessStats() processStats {
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		return processStats{}
	}
	stats := processStats{
		cpuSeconds: float64(usage.Utime.Sec+usage.Stime.Sec) +
			float64(usage.Utime.Usec+usage.Stime.Usec)/1e6,
		residentBytes: float64(usage.Maxrss),
	}
	if runtime.GOOS == "linux" {
		stats.residentBytes *= 1024
		if raw, err := os.ReadFile("/proc/self/statm"); err == nil {
			fields := strings.Fields(string(raw))
			if len(fields) >= 2 {
				if pages, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
					stats.residentBytes = float64(pages) * float64(syscall.Getpagesize())
				}
			}
		}
	} else if runtime.GOOS == "darwin" {
		// Darwin reports Maxrss in bytes.
	} else {
		// FreeBSD reports Maxrss in KiB.
		stats.residentBytes *= 1024
	}
	return stats
}
