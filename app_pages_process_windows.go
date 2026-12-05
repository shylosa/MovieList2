package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	pagesKernel32             = windows.NewLazySystemDLL("kernel32.dll")
	pagesGetProcessIDOfThread = pagesKernel32.NewProc("GetProcessIdOfThread")
	pagesIsProcessInJob       = pagesKernel32.NewProc("IsProcessInJob")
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

func runPagesGitProcess(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("create Pages Git job: %w", err)
	}
	defer windows.CloseHandle(job)
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		return nil, fmt.Errorf("configure Pages Git job: %w", err)
	}

	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_SUSPENDED}
	// Keep job cancellation armed while Wait drains pipes after the root exits.
	cmd.Cancel = nil
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	if err := startPagesGitInJob(ctx, cmd.Process, job); err != nil {
		// Startup failed with the initial thread still suspended.
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, err
	}

	terminated := make(chan error, 1)
	stop := context.AfterFunc(ctx, func() {
		terminated <- stopPagesGitJob(job)
	})
	waitErr := cmd.Wait()
	if stop() {
		err = stopPagesGitJob(job)
	} else {
		err = <-terminated
	}
	if err != nil {
		return output.Bytes(), fmt.Errorf("terminate Pages Git job: %w", err)
	}
	if waitErr == nil {
		waitErr = ctx.Err()
	}
	return output.Bytes(), waitErr
}

func startPagesGitInJob(ctx context.Context, process *os.Process, job windows.Handle) error {
	var assignErr error
	if err := process.WithHandle(func(handle uintptr) {
		assignErr = windows.AssignProcessToJobObject(job, windows.Handle(handle))
	}); err != nil {
		return fmt.Errorf("get Pages Git process handle: %w", err)
	}
	if assignErr != nil {
		return fmt.Errorf("assign Pages Git process to job: %w", assignErr)
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	// os/exec closes the primary thread handle. Look up the thread in our
	// suspended process and resume it only after the job owns the process.
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return fmt.Errorf("list Pages Git threads: %w", err)
	}
	defer windows.CloseHandle(snapshot)
	entry := windows.ThreadEntry32{}
	entry.Size = uint32(unsafe.Sizeof(entry))
	for err := windows.Thread32First(snapshot, &entry); ; err = windows.Thread32Next(snapshot, &entry) {
		if err != nil {
			return fmt.Errorf("find suspended Pages Git thread: %w", err)
		}
		if entry.OwnerProcessID != uint32(process.Pid) {
			continue
		}
		thread, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME|windows.THREAD_QUERY_LIMITED_INFORMATION, false, entry.ThreadID)
		if err != nil {
			return fmt.Errorf("open Pages Git thread: %w", err)
		}
		defer windows.CloseHandle(thread)
		// A terminated thread ID can be recycled between the snapshot and open.
		owner, _, ownerErr := pagesGetProcessIDOfThread.Call(uintptr(thread))
		if owner == 0 {
			return fmt.Errorf("get Pages Git thread owner: %w", ownerErr)
		}
		if owner != uintptr(process.Pid) {
			return fmt.Errorf("Pages Git thread no longer belongs to the suspended process")
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := windows.ResumeThread(thread); err != nil {
			return fmt.Errorf("resume Pages Git thread: %w", err)
		}
		return nil
	}
}

func stopPagesGitJob(job windows.Handle) (err error) {
	defer func() {
		if err != nil {
			err = errors.Join(err, windows.TerminateJobObject(job, 1))
		}
	}()

	// Reject new members while draining the job. Win32 can report an empty
	// job before members killed by TerminateJobObject signal their exit.
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE | windows.JOB_OBJECT_LIMIT_ACTIVE_PROCESS
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		return fmt.Errorf("close Pages Git job to new processes: %w", err)
	}
	deadline := time.Now().Add(pagesGitWaitDelay)
	for {
		ids, err := pagesGitJobProcessIDs(job)
		if err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("Pages Git job still has %d active processes", len(ids))
		}
		for _, pid := range ids {
			if err := stopPagesGitJobProcess(job, uint32(pid), deadline); err != nil {
				return err
			}
		}
	}
}

func pagesGitJobProcessIDs(job windows.Handle) ([]uintptr, error) {
	// JOBOBJECT_BASIC_PROCESS_ID_LIST starts with two DWORDs followed by
	// an array of pointer-sized IDs. Use pointer-aligned storage.
	const word = int(unsafe.Sizeof(uintptr(0)))
	const headerWords = 8 / word
	size := 16
	for {
		buf := make([]uintptr, headerWords+size)
		header := (*[2]uint32)(unsafe.Pointer(&buf[0]))
		err := windows.QueryInformationJobObject(job, windows.JobObjectBasicProcessIdList,
			uintptr(unsafe.Pointer(header)), uint32(len(buf)*word), nil)
		if errors.Is(err, windows.ERROR_MORE_DATA) {
			size = max(size*2, int(header[0]))
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("list Pages Git job processes: %w", err)
		}
		return buf[headerWords : headerWords+int(header[1])], nil
	}
}

func stopPagesGitJobProcess(job windows.Handle, pid uint32, deadline time.Time) error {
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_TERMINATE, false, pid)
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return nil // The listed process exited before its handle could be opened.
	}
	if err != nil {
		return fmt.Errorf("open Pages Git job process: %w", err)
	}
	defer windows.CloseHandle(handle)

	var member uint32
	ok, _, memberErr := pagesIsProcessInJob.Call(uintptr(handle), uintptr(job), uintptr(unsafe.Pointer(&member)))
	if ok == 0 {
		return fmt.Errorf("check Pages Git job membership: %w", memberErr)
	}
	if member == 0 {
		return nil // The PID was recycled outside the job.
	}
	terminateErr := windows.TerminateProcess(handle, 1)
	timeout := max(0, time.Until(deadline).Milliseconds())
	state, waitErr := windows.WaitForSingleObject(handle, uint32(timeout))
	if waitErr != nil || state != windows.WAIT_OBJECT_0 {
		return errors.Join(fmt.Errorf("wait for Pages Git job process %d: state=%d", pid, state), terminateErr, waitErr)
	}
	return nil
}
