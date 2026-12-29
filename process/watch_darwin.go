package process

import (
	"os"
	"os/exec"
	"syscall"
	"unsafe"
)

const watchGroup = `
trap '' HUP
IFS= read -r done || kill -KILL 0
`

func startGroupWatch(pgid int) (*groupWatch, error) {
	reader, lifetime, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer reader.Close()

	cmd := exec.Command("/bin/sh", "-c", watchGroup)
	cmd.Env = []string{}
	cmd.Stdin = reader
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: pgid}
	if err := cmd.Start(); err != nil {
		lifetime.Close()
		return nil, err
	}
	w := &groupWatch{pid: cmd.Process.Pid, lifetime: lifetime, exited: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(w.exited)
	}()
	return w, nil
}

func (w *groupWatch) onlyMember(pgid int) (bool, error) {
	const (
		procInfoListPIDs = 1
		procPgrpOnly     = 2
	)
	var pids [2]int32
	n, _, err := syscall.Syscall6(syscall.SYS_PROC_INFO, procInfoListPIDs, procPgrpOnly,
		uintptr(pgid), 0, uintptr(unsafe.Pointer(&pids[0])), unsafe.Sizeof(pids))
	if err != 0 {
		return false, err
	}
	return n == unsafe.Sizeof(pids[0]) && pids[0] == int32(w.pid), nil
}
