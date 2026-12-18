//go:build windows

package proc

import (
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/usage"
)

// tree is a Windows job object holding the process and every child it starts.
type tree struct{ job windows.Handle }

func prepare(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.BELOW_NORMAL_PRIORITY_CLASS | windows.CREATE_NO_WINDOW,
		HideWindow:    true,
	}
}

// adopt puts the started process in a job object that kills its whole tree when closed.
func adopt(c *exec.Cmd) (*tree, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
			LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
		},
	}
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		windows.CloseHandle(job)
		return nil, err
	}
	ph, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(c.Process.Pid))
	if err != nil {
		windows.CloseHandle(job)
		return nil, err
	}
	defer windows.CloseHandle(ph)
	if err := windows.AssignProcessToJobObject(job, ph); err != nil {
		windows.CloseHandle(job)
		return nil, err
	}
	return &tree{job: job}, nil
}

func kill(c *exec.Cmd, t *tree) {
	if t != nil {
		windows.TerminateJobObject(t.job, 1)
		return
	}
	c.Process.Kill()
}

// sample measures every process in the tree.
func (t *tree) sample() (usage.Sample, bool) {
	if t == nil || t.job == 0 {
		return usage.Sample{}, false
	}
	s, err := usage.JobSample(t.job)
	return s, err == nil
}

// release closes the job object, which ends any process still in it.
func release(t *tree) {
	if t != nil && t.job != 0 {
		windows.CloseHandle(t.job)
		t.job = 0
	}
}
