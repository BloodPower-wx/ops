package ops

import (
	"fmt"

	"golang.org/x/sys/unix"
)

func jarProcessIdentity(pid int) string {
	if pid < 1 {
		return ""
	}
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || int(info.Proc.P_pid) != pid || info.Proc.P_starttime.Sec == 0 {
		return ""
	}
	return fmt.Sprintf("%d:%d", info.Proc.P_starttime.Sec, info.Proc.P_starttime.Usec)
}
