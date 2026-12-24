//go:build linux

package ops

import (
	"os"
	"testing"
)

func TestReadSystemMetricsReportsHostMemoryAndRootDisk(t *testing.T) {
	metrics := ReadSystemMetrics("/", "/")
	if metrics.Memory.TotalBytes <= 0 || metrics.Memory.UsedBytes <= 0 || metrics.Memory.Percent <= 0 || metrics.Memory.Percent > 100 {
		t.Fatalf("unexpected memory snapshot %#v", metrics.Memory)
	}
	if len(metrics.Disks) != 1 {
		t.Fatalf("duplicate mount was not deduplicated: %#v", metrics.Disks)
	}
	disk := metrics.Disks[0]
	if disk.TotalBytes <= 0 || disk.UsedBytes <= 0 || disk.Percent <= 0 || disk.Percent > 100 || disk.Path != "/" {
		t.Fatalf("unexpected root disk snapshot %#v", disk)
	}
}

func TestProcessRSSBytesReadsOwnProcess(t *testing.T) {
	if got := ProcessRSSBytes(os.Getpid()); got <= 0 {
		t.Errorf("ProcessRSSBytes(self) = %d, want > 0", got)
	}
	if got := ProcessRSSBytes(0); got != 0 {
		t.Errorf("ProcessRSSBytes(0) = %d, want 0", got)
	}
}
