package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

func pagesGitUnavailable() string {
	for _, key := range []string{"ProgramW6432", "ProgramFiles", "ProgramFiles(x86)", "LOCALAPPDATA"} {
		base := os.Getenv(key)
		if base == "" {
			continue
		}
		if key == "LOCALAPPDATA" {
			base = filepath.Join(base, "Programs")
		}
		if fi, err := os.Stat(filepath.Join(base, "Git", "cmd", "git.exe")); err == nil && fi.Mode().IsRegular() {
			return "Git встановлено, але його не знайдено через PATH застосунку"
		}
	}
	return "Git не знайдено у PATH або в типових каталогах встановлення. Встановіть Git чи додайте його до PATH"
}

func configurePagesGitProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	cmd.Cancel = func() error {
		// Git for Windows starts transport and credential helper processes.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		kill := exec.CommandContext(ctx, filepath.Join(os.Getenv("SystemRoot"), "System32", "taskkill.exe"),
			"/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))
		kill.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		if err := kill.Run(); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
}
