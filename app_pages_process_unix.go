//go:build unix

package main

import (
	"os/exec"
	"syscall"
)

func pagesGitUnavailable() string {
	return "Git не знайдено у PATH. Перевірте встановлення Git та PATH застосунку"
}

func configurePagesGitProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
