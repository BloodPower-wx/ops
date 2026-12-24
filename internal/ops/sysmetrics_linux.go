//go:build linux

package ops

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// ReadSystemMetrics samples host memory from /proc/meminfo and disk usage from
// statfs. Each path contributes its filesystem once, in argument order, so a
// caller can pass "/" and the data directory without repeating a mount.
func ReadSystemMetrics(diskPaths ...string) SystemMetrics {
	metrics := SystemMetrics{Disks: []DiskStat{}}
	if data, err := os.ReadFile("/proc/meminfo"); err == nil {
		metrics.Memory = parseMeminfo(data)
	}
	seen := make(map[syscall.Fsid]struct{}, len(diskPaths))
	for _, path := range diskPaths {
		if path == "" {
			continue
		}
		var stat syscall.Statfs_t
		if err := syscall.Statfs(path, &stat); err != nil || stat.Bsize <= 0 || stat.Blocks == 0 {
			continue
		}
		if _, ok := seen[stat.Fsid]; ok {
			continue
		}
		seen[stat.Fsid] = struct{}{}
		blockSize := uint64(stat.Bsize)
		total := stat.Blocks * blockSize
		free := stat.Bavail * blockSize
		used := (stat.Blocks - stat.Bfree) * blockSize
		metrics.Disks = append(metrics.Disks, DiskStat{
			Path:       path,
			TotalBytes: int64(total),
			UsedBytes:  int64(used),
			FreeBytes:  int64(free),
			Percent:    percentOf(used, used+free),
		})
	}
	return metrics
}

// ProcessRSSBytes returns the resident set size of pid in bytes, or 0 when the
// process has exited or /proc is unavailable.
func ProcessRSSBytes(pid int) int64 {
	if pid < 1 {
		return 0
	}
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "statm"))
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(data))
	if len(fields) < 2 {
		return 0
	}
	pages, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || pages <= 0 {
		return 0
	}
	return pages * int64(os.Getpagesize())
}
