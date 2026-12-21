//go:build linux

package verify

import (
	"os"
	"strconv"
	"strings"
	"syscall"
)

// currentAndPeakRSSBytes reads /proc/self/status VmRSS and VmHWM (falls back to rusage.Maxrss * 1024 on Linux).
func currentAndPeakRSSBytes() (currentBytes, peakBytes int64) {
	if raw, err := os.ReadFile("/proc/self/status"); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(line, "VmRSS:") {
				fields := strings.Fields(line)
				if len(fields) >= 2 {
					if kb, err := strconv.ParseInt(fields[1], 10, 64); err == nil {
						currentBytes = kb * 1024
					}
				}
			} else if strings.HasPrefix(line, "VmHWM:") {
				fields := strings.Fields(line)
				if len(fields) >= 2 {
					if kb, err := strconv.ParseInt(fields[1], 10, 64); err == nil {
						peakBytes = kb * 1024
					}
				}
			}
		}
	}
	if peakBytes == 0 {
		var ru syscall.Rusage
		if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err == nil {
			peakBytes = int64(ru.Maxrss) * 1024
		}
	}
	if currentBytes == 0 {
		currentBytes = peakBytes
	}
	return currentBytes, peakBytes
}
