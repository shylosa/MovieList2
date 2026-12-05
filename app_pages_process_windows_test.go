package main

import (
	"context"
	"os"
	"testing"

	"golang.org/x/sys/windows"
)

func TestPagesWindowsJobAfterParentExit(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ln := pagesTestProcessListener(t)
	cmd := pagesTestProcessCommand(ctx, "parent-exits", ln.Addr().String())
	input, release, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	defer release.Close()
	cmd.Stdin = input
	done := make(chan error, 1)
	go func() {
		_, err := runPagesGitProcess(ctx, cmd)
		done <- err
	}()
	conn, parentPID, childPID := pagesTestAcceptProcess(t, ln)
	parent := pagesTestWindowsProcess(t, parentPID)
	child := pagesTestWindowsProcess(t, childPID)
	if _, err := release.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	if state, err := windows.WaitForSingleObject(parent, 8000); err != nil || state != windows.WAIT_OBJECT_0 {
		t.Fatalf("parent did not exit normally: state=%d err=%v", state, err)
	}
	var exitCode uint32
	if err := windows.GetExitCodeProcess(parent, &exitCode); err != nil || exitCode != 0 {
		t.Fatalf("parent exit code=%d err=%v", exitCode, err)
	}
	if state, err := windows.WaitForSingleObject(child, 0); err != nil || state != uint32(windows.WAIT_TIMEOUT) {
		t.Fatalf("child should be active after parent exit: state=%d err=%v", state, err)
	}
	cancel()
	pagesTestAssertWaitCanceled(t, done)
	if state, err := windows.WaitForSingleObject(child, 0); err != nil || state != windows.WAIT_OBJECT_0 {
		t.Fatalf("child still alive after Wait: state=%d err=%v", state, err)
	}
	pagesTestAssertConnectionClosed(t, conn)
}

func pagesTestWindowsProcess(t *testing.T, pid int) windows.Handle {
	t.Helper()
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = windows.CloseHandle(handle) })
	return handle
}
