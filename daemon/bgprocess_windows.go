//go:build windows

package main

import (
	"fmt"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// createNoWindow starts a console program with no window (syscall does not name it).
const createNoWindow = 0x08000000

// backgroundCommand runs line through cmd.exe, as run_command does
// (shellCommand), with env, no console window of its own, and SUSPENDED:
// startBackgroundTree puts it in its job before it runs an instruction. It is
// bound to no context: it outlives the call.
func backgroundCommand(line string, env []string) *exec.Cmd {
	cmd := exec.Command("cmd.exe")
	cmd.Env = env // never nil: nil would hand it the daemon's environment
	// Passed as written: cmd.exe parses its own command line.
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CmdLine:       `/d /s /c "` + line + `"`,
		CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP | createNoWindow | windows.CREATE_SUSPENDED,
		HideWindow:    true,
	}
	return cmd
}

// bgTree is what stopping a background process and everything it started
// needs on Windows: a JOB OBJECT of its own. Every process cmd.exe starts --
// npm, node, python -- joins it, TerminateJobObject ends them all in one call,
// and KILL_ON_JOB_CLOSE ends them too if this daemon is killed, which a
// process group could not do (mcp/procgroup_windows.go, the same mechanism for
// MCP servers). No taskkill: stopping starts no program.
type bgTree struct{ job windows.Handle }

// startBackgroundTree starts cmd suspended, assigns it to a new job, and only
// then lets it run, so nothing it starts can escape the job. A tree that cannot
// be contained is not started: a server nobody can stop is worse than none.
func startBackgroundTree(cmd *exec.Cmd) (*bgTree, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("creating a job object to contain it: %w", err)
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
			LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
		},
	}
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		_ = windows.CloseHandle(job)
		return nil, fmt.Errorf("making its job object kill on close: %w", err)
	}
	if err := cmd.Start(); err != nil {
		_ = windows.CloseHandle(job)
		return nil, err
	}
	fail := func(err error) (*bgTree, error) {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = windows.CloseHandle(job)
		return nil, err
	}
	// cmd holds the process's handle until Wait, so the pid is still this one.
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		return fail(fmt.Errorf("opening it to contain it: %w", err))
	}
	err = windows.AssignProcessToJobObject(job, h)
	_ = windows.CloseHandle(h)
	if err != nil {
		return fail(fmt.Errorf("adding it to its job object: %w", err))
	}
	if err := resumeSuspended(uint32(cmd.Process.Pid)); err != nil {
		return fail(fmt.Errorf("letting it run: %w", err))
	}
	return &bgTree{job: job}, nil
}

// resumeSuspended lets a CREATE_SUSPENDED process run by resuming its threads
// (Windows has no documented process-wide resume); a copy of
// mcp/procgroup_windows.go's resumeProcess, which that package does not export.
// The snapshot holds every thread on the machine, hence the owner filter.
func resumeSuspended(pid uint32) error {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer func() { _ = windows.CloseHandle(snap) }()
	var entry windows.ThreadEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	resumed := 0
	for err = windows.Thread32First(snap, &entry); err == nil; err = windows.Thread32Next(snap, &entry) {
		if entry.OwnerProcessID != pid {
			continue
		}
		th, oerr := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
		if oerr != nil {
			continue
		}
		_, _ = windows.ResumeThread(th)
		_ = windows.CloseHandle(th)
		resumed++
	}
	if resumed == 0 {
		return fmt.Errorf("no thread of process %d to resume", pid)
	}
	return nil
}

// terminate ends every process in the job. Windows has no polite signal for a
// windowless tree, so asking and making are the same call.
func (t *bgTree) terminate(bool) {
	if t != nil && t.job != 0 {
		_ = windows.TerminateJobObject(t.job, 1)
	}
}

// release closes the job once the process has been waited for. With
// KILL_ON_JOB_CLOSE that also ends anything it left running.
func (t *bgTree) release() {
	if t != nil && t.job != 0 {
		_ = windows.CloseHandle(t.job)
		t.job = 0
	}
}
