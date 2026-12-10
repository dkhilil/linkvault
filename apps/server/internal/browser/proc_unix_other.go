//go:build unix && !linux

package browser

import "syscall"

func setParentDeathSignal(*syscall.SysProcAttr) {}
