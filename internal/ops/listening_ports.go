package ops

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// ListeningPorts returns the distinct TCP ports the process listens on,
// sorted ascending. It reads Linux /proc and returns nil elsewhere.
func ListeningPorts(pid int) []string {
	if pid < 1 {
		return nil
	}
	directory := filepath.Join("/proc", strconv.Itoa(pid), "fd")
	entries, err := os.ReadDir(directory)
	if err != nil {
		return nil
	}
	inodes := make(map[string]struct{})
	for _, entry := range entries {
		target, err := os.Readlink(filepath.Join(directory, entry.Name()))
		if err != nil {
			continue
		}
		if inode, ok := strings.CutPrefix(target, "socket:["); ok && strings.HasSuffix(inode, "]") {
			inodes[strings.TrimSuffix(inode, "]")] = struct{}{}
		}
	}
	if len(inodes) == 0 {
		return nil
	}
	ports := make(map[int]struct{})
	for _, name := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		data, err := os.ReadFile(name)
		if err == nil {
			collectListeningPorts(data, inodes, ports)
		}
	}
	if len(ports) == 0 {
		return nil
	}
	ordered := make([]int, 0, len(ports))
	for port := range ports {
		ordered = append(ordered, port)
	}
	sort.Ints(ordered)
	result := make([]string, len(ordered))
	for index, port := range ordered {
		result[index] = strconv.Itoa(port)
	}
	return result
}

func collectListeningPorts(table []byte, inodes map[string]struct{}, ports map[int]struct{}) {
	for _, line := range strings.Split(string(table), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 10 || fields[3] != "0A" {
			continue
		}
		if _, ok := inodes[fields[9]]; !ok {
			continue
		}
		index := strings.LastIndexByte(fields[1], ':')
		if index < 0 {
			continue
		}
		port, err := strconv.ParseUint(fields[1][index+1:], 16, 16)
		if err != nil || port == 0 {
			continue
		}
		ports[int(port)] = struct{}{}
	}
}
