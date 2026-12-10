//go:build !unix

package browser

import (
	"os"
	"os/exec"
)

func setProcAttr(*exec.Cmd) {}

func killProcessGroup(p *os.Process) { p.Kill() }
