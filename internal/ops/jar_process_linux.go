package ops

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func jarProcessIdentity(pid int) string {
	if pid < 1 {
		return ""
	}
	stat, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return ""
	}
	// The command name in field 2 can contain ')' and spaces. Fields after
	// its final ')' begin at 3, so the start time (field 22) is offset 19.
	index := strings.LastIndexByte(string(stat), ')')
	if index < 0 {
		return ""
	}
	fields := strings.Fields(string(stat[index+1:]))
	if len(fields) <= 19 || fields[0] == "Z" || fields[0] == "X" {
		return ""
	}
	if _, err := strconv.ParseUint(fields[19], 10, 64); err != nil {
		return ""
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil || len(strings.TrimSpace(string(boot))) == 0 {
		return ""
	}
	return strings.TrimSpace(string(boot)) + ":" + fields[19]
}
