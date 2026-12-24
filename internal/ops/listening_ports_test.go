package ops

import "testing"

func TestCollectListeningPortsMatchesProcessSockets(t *testing.T) {
	inodes := map[string]struct{}{"111": {}, "222": {}, "333": {}}
	table := "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n" +
		"   0: 00000000:1F90 00000000:0000 0A 00000000:00000001 00:00000000 00000000  1000        0 111 1 0000000000000000 100 0 0 10 0\n" +
		"   1: 0100007F:2328 00000000:0000 0A 00000000:00000001 00:00000000 00000000  1000        0 222 1 0000000000000000 100 0 0 10 0\n" +
		"   2: 00000000:0050 00000000:0000 01 00000000:00000001 00:00000000 00000000  1000        0 333 1 0000000000000000 100 0 0 10 0\n" +
		"   3: 00000000:1F91 00000000:0000 0A 00000000:00000001 00:00000000 00000000  1000        0 999 1 0000000000000000 100 0 0 10 0\n"
	ports := make(map[int]struct{})
	collectListeningPorts([]byte(table), inodes, ports)
	if len(ports) != 2 {
		t.Fatalf("collected ports = %v, want 8080 and 9000", ports)
	}
	for _, want := range []int{8080, 9000} {
		if _, ok := ports[want]; !ok {
			t.Fatalf("collected ports = %v, missing %d", ports, want)
		}
	}
}

func TestListeningPortsRejectsInvalidPIDs(t *testing.T) {
	for _, pid := range []int{-1, 0} {
		if ports := ListeningPorts(pid); len(ports) != 0 {
			t.Fatalf("ListeningPorts(%d) = %v, want none", pid, ports)
		}
	}
}
