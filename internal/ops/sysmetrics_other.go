//go:build !linux

package ops

// ReadSystemMetrics reports no host data outside Linux; the panel UI hides the
// resource summary when memory totals are zero.
func ReadSystemMetrics(...string) SystemMetrics {
	return SystemMetrics{Disks: []DiskStat{}}
}

// ProcessRSSBytes reports 0 outside Linux, where /proc is unavailable.
func ProcessRSSBytes(int) int64 {
	return 0
}
