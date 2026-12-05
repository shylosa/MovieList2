//go:build unix

package main

import (
	"context"
	"os/exec"
	"syscall"
)

func pagesGitUnavailable() string {
	return "Git не знайдено у PATH. Перевірте встановлення Git та PATH застосунку"
}

func runPagesGitProcess(_ context.Context, cmd *exec.Cmd) ([]byte, error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	return cmd.CombinedOutput()
}
