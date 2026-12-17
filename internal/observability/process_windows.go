//go:build windows

package observability

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var getProcessMemoryInfo = windows.NewLazySystemDLL("kernel32.dll").NewProc("K32GetProcessMemoryInfo")

type processMemoryCounters struct {
	cb                         uint32
	pageFaultCount             uint32
	peakWorkingSetSize         uintptr
	workingSetSize             uintptr
	quotaPeakPagedPoolUsage    uintptr
	quotaPagedPoolUsage        uintptr
	quotaPeakNonPagedPoolUsage uintptr
	quotaNonPagedPoolUsage     uintptr
	pagefileUsage              uintptr
	peakPagefileUsage          uintptr
}

func readProcessStats() processStats {
	var stats processStats
	var creationTime, exitTime, kernelTime, userTime windows.Filetime
	if err := windows.GetProcessTimes(windows.CurrentProcess(), &creationTime, &exitTime, &kernelTime, &userTime); err == nil {
		stats.cpuSeconds = float64(filetimeTicks(kernelTime)+filetimeTicks(userTime)) / float64(1e7)
	}

	var memory processMemoryCounters
	memory.cb = uint32(unsafe.Sizeof(memory))
	status, _, _ := getProcessMemoryInfo.Call(
		uintptr(windows.CurrentProcess()),
		uintptr(unsafe.Pointer(&memory)),
		uintptr(memory.cb),
	)
	if status != 0 {
		stats.residentBytes = float64(memory.workingSetSize)
	}
	return stats
}

func filetimeTicks(value windows.Filetime) uint64 {
	return uint64(value.LowDateTime) | uint64(value.HighDateTime)<<32
}
