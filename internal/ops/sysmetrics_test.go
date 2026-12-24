package ops

import "testing"

func TestParseMeminfoComputesUsedFromAvailable(t *testing.T) {
	data := []byte("MemTotal:        8000000 kB\n" +
		"MemFree:         1000000 kB\n" +
		"MemAvailable:    3000000 kB\n" +
		"Buffers:          200000 kB\n" +
		"Cached:          1500000 kB\n" +
		"SwapTotal:       2000000 kB\n" +
		"SwapFree:        1500000 kB\n")
	got := parseMeminfo(data)
	if got.TotalBytes != 8000000*1024 {
		t.Errorf("TotalBytes = %d, want %d", got.TotalBytes, 8000000*1024)
	}
	if got.AvailableBytes != 3000000*1024 {
		t.Errorf("AvailableBytes = %d, want %d", got.AvailableBytes, 3000000*1024)
	}
	if got.UsedBytes != 5000000*1024 {
		t.Errorf("UsedBytes = %d, want %d", got.UsedBytes, 5000000*1024)
	}
	if got.SwapTotalBytes != 2000000*1024 || got.SwapUsedBytes != 500000*1024 {
		t.Errorf("swap = %d/%d, want %d/%d", got.SwapUsedBytes, got.SwapTotalBytes, 500000*1024, 2000000*1024)
	}
	if got.Percent != 62.5 {
		t.Errorf("Percent = %v, want 62.5", got.Percent)
	}
}

func TestParseMeminfoFallsBackWithoutMemAvailable(t *testing.T) {
	data := []byte("MemTotal:        4000000 kB\n" +
		"MemFree:         1000000 kB\n" +
		"Buffers:          500000 kB\n" +
		"Cached:          1500000 kB\n" +
		"SReclaimable:     200000 kB\n" +
		"Shmem:            100000 kB\n")
	got := parseMeminfo(data)
	wantAvailable := int64(1000000+500000+1500000+200000-100000) * 1024
	if got.AvailableBytes != wantAvailable {
		t.Errorf("AvailableBytes = %d, want %d", got.AvailableBytes, wantAvailable)
	}
	if got.UsedBytes != got.TotalBytes-wantAvailable {
		t.Errorf("UsedBytes = %d, want %d", got.UsedBytes, got.TotalBytes-wantAvailable)
	}
	if got.SwapTotalBytes != 0 || got.SwapUsedBytes != 0 {
		t.Errorf("swap without swap lines = %d/%d, want 0/0", got.SwapUsedBytes, got.SwapTotalBytes)
	}
}

func TestParseMeminfoRejectsMissingTotal(t *testing.T) {
	if got := parseMeminfo([]byte("MemFree: 100 kB\n")); got != (MemoryStat{}) {
		t.Errorf("parseMeminfo without MemTotal = %#v, want zero", got)
	}
	if got := parseMeminfo(nil); got != (MemoryStat{}) {
		t.Errorf("parseMeminfo(nil) = %#v, want zero", got)
	}
}

func TestParseMeminfoClampsAvailableToTotal(t *testing.T) {
	data := []byte("MemTotal: 1000 kB\nMemAvailable: 5000 kB\n")
	got := parseMeminfo(data)
	if got.AvailableBytes != 1000*1024 || got.UsedBytes != 0 || got.Percent != 0 {
		t.Errorf("unexpected clamp result %#v", got)
	}
}
