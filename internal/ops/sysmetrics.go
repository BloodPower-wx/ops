package ops

import (
	"math"
	"strconv"
	"strings"
)

// MemoryStat is a host memory snapshot in bytes.
type MemoryStat struct {
	TotalBytes     int64   `json:"totalBytes"`
	UsedBytes      int64   `json:"usedBytes"`
	AvailableBytes int64   `json:"availableBytes"`
	SwapTotalBytes int64   `json:"swapTotalBytes"`
	SwapUsedBytes  int64   `json:"swapUsedBytes"`
	Percent        float64 `json:"percent"`
}

// DiskStat is the usage of one mounted filesystem.
type DiskStat struct {
	Path       string  `json:"path"`
	TotalBytes int64   `json:"totalBytes"`
	UsedBytes  int64   `json:"usedBytes"`
	FreeBytes  int64   `json:"freeBytes"`
	Percent    float64 `json:"percent"`
}

// SystemMetrics is the host resource snapshot shown on the apps page.
type SystemMetrics struct {
	Memory MemoryStat `json:"memory"`
	Disks  []DiskStat `json:"disks"`
}

func percentOf(part, whole uint64) float64 {
	if whole == 0 {
		return 0
	}
	return math.Round(float64(part)*1000/float64(whole)) / 10
}

// parseMeminfo converts /proc/meminfo text into a MemoryStat. Values in the
// file are expressed in kB; missing fields degrade to zero.
func parseMeminfo(data []byte) MemoryStat {
	values := make(map[string]int64)
	for _, line := range strings.Split(string(data), "\n") {
		name, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		value, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil {
			continue
		}
		values[strings.TrimSpace(name)] = value * 1024
	}
	total := values["MemTotal"]
	if total <= 0 {
		return MemoryStat{}
	}
	available, ok := values["MemAvailable"]
	if !ok {
		// Kernels before 3.14 do not report MemAvailable.
		available = values["MemFree"] + values["Buffers"] + values["Cached"] + values["SReclaimable"] - values["Shmem"]
	}
	if available < 0 {
		available = 0
	}
	if available > total {
		available = total
	}
	used := total - available
	swapTotal := values["SwapTotal"]
	swapUsed := swapTotal - values["SwapFree"]
	if swapTotal < 0 {
		swapTotal = 0
	}
	if swapUsed < 0 {
		swapUsed = 0
	}
	if swapUsed > swapTotal {
		swapUsed = swapTotal
	}
	return MemoryStat{
		TotalBytes:     total,
		UsedBytes:      used,
		AvailableBytes: available,
		SwapTotalBytes: swapTotal,
		SwapUsedBytes:  swapUsed,
		Percent:        percentOf(uint64(used), uint64(total)),
	}
}
