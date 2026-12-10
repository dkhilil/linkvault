package browser

import "syscall"

// setParentDeathSignal makes the kernel kill the browser if the server dies
// without closing it, so no orphaned browser keeps running.
func setParentDeathSignal(attr *syscall.SysProcAttr) {
	attr.Pdeathsig = syscall.SIGKILL
}
