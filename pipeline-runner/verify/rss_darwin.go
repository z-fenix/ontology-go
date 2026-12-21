//go:build darwin

package verify

import "syscall"

// currentAndPeakRSSBytes returns current (approximated via maxrss on darwin) and peak resident set size in bytes.
// On Darwin/macOS, rusage.Maxrss is reported in bytes.
func currentAndPeakRSSBytes() (currentBytes, peakBytes int64) {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return 0, 0
	}
	return int64(ru.Maxrss), int64(ru.Maxrss)
}
