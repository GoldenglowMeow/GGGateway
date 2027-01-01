package browserproc

import (
	"fmt"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Keep the main thread suspended until the browser belongs to our job, so
// even the earliest renderer processes inherit the same lifetime.
func startTree(cmd *exec.Cmd) (*processTree, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("无法创建浏览器作业对象：%w", err)
	}
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		windows.CloseHandle(job)
		return nil, fmt.Errorf("无法配置浏览器作业对象：%w", err)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_SUSPENDED}
	if err = cmd.Start(); err != nil {
		windows.CloseHandle(job)
		return nil, err
	}
	if err = assignAndResume(job, uint32(cmd.Process.Pid)); err != nil {
		windows.CloseHandle(job)
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, fmt.Errorf("无法接管浏览器子进程：%w", err)
	}
	launcherPID := uintptr(cmd.Process.Pid)
	return &processTree{
		stop: func() error { return windows.CloseHandle(job) },
		hasChild: func() (bool, error) {
			// JOBOBJECT_BASIC_PROCESS_ID_LIST. A signalled launcher may
			// still appear in the job briefly. It cannot be its own successor.
			var info struct {
				assigned, count uint32
				pids            [64]uintptr
			}
			err := windows.QueryInformationJobObject(job, windows.JobObjectBasicProcessIdList, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil)
			if err == windows.ERROR_MORE_DATA {
				return true, nil
			}
			if err != nil {
				return false, err
			}
			for _, pid := range info.pids[:min(int(info.count), len(info.pids))] {
				if pid != 0 && pid != launcherPID {
					return true, nil
				}
			}
			return info.assigned > 1, nil
		},
	}, nil
}

func assignAndResume(job windows.Handle, pid uint32) error {
	child, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(child)
	if err = windows.AssignProcessToJobObject(job, child); err != nil {
		return err
	}

	// os/exec closes the initial thread handle after CreateProcess.
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(snap)
	var entry windows.ThreadEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	for err = windows.Thread32First(snap, &entry); err == nil; err = windows.Thread32Next(snap, &entry) {
		if entry.OwnerProcessID != pid {
			continue
		}
		thread, e := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
		if e != nil {
			return e
		}
		defer windows.CloseHandle(thread)
		_, e = windows.ResumeThread(thread)
		return e
	}
	return err
}
