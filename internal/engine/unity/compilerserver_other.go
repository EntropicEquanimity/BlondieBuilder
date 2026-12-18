//go:build !windows

package unity

// The stray compiler server problem has only been seen on Windows, so other systems skip the check.

func osListProcesses() ([]procInfo, error) { return nil, nil }

func osStopProcess(uint32) error { return nil }
