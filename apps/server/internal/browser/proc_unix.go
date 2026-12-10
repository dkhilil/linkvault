//go:build unix

package browser

import (
	"os"
	"os/exec"
	"syscall"
)

// setProcAttr puts the browser in its own process group, so killing the
// group also stops the helper processes it forked.
func setProcAttr(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	setParentDeathSignal(cmd.SysProcAttr)
}

func killProcessGroup(p *os.Process) {
	syscall.Kill(-p.Pid, syscall.SIGKILL)
}
