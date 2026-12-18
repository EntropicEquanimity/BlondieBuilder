//go:build windows

package usage

import (
	"runtime"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32                 = windows.NewLazySystemDLL("kernel32.dll")
	psapi                    = windows.NewLazySystemDLL("psapi.dll")
	procGlobalMemoryStatusEx = kernel32.NewProc("GlobalMemoryStatusEx")
	procGetSystemTimes       = kernel32.NewProc("GetSystemTimes")
	procGetProcessMemoryInfo = psapi.NewProc("GetProcessMemoryInfo")
)

type processMemoryCounters struct {
	CB                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
}

type memoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

type jobAccounting struct {
	TotalUserTime             int64 // 100 ns units
	TotalKernelTime           int64
	ThisPeriodTotalUserTime   int64
	ThisPeriodTotalKernelTime int64
	TotalPageFaultCount       uint32
	TotalProcesses            uint32
	ActiveProcesses           uint32
	TotalTerminatedProcesses  uint32
}

// JobSample looks at every process in a Windows job object.
func JobSample(job windows.Handle) (Sample, error) {
	s := Sample{At: time.Now()}
	var acc jobAccounting
	if err := windows.QueryInformationJobObject(job, windows.JobObjectBasicAccountingInformation,
		uintptr(unsafe.Pointer(&acc)), uint32(unsafe.Sizeof(acc)), nil); err != nil {
		return s, err
	}
	s.CPU = time.Duration(acc.TotalUserTime+acc.TotalKernelTime) * 100
	// JOBOBJECT_BASIC_PROCESS_ID_LIST: two 32-bit counts, then the ids as pointer-sized values.
	var list struct {
		Assigned, InList uint32
		IDs              [512]uintptr
	}
	if err := windows.QueryInformationJobObject(job, windows.JobObjectBasicProcessIdList,
		uintptr(unsafe.Pointer(&list)), uint32(unsafe.Sizeof(list)), nil); err != nil {
		return s, nil // CPU is still worth having
	}
	for _, pid := range list.IDs[:min(int(list.InList), len(list.IDs))] {
		if p, ok := process(uint32(pid)); ok {
			s.Processes = append(s.Processes, p)
			s.Memory += p.Memory
		}
	}
	return s, nil
}

func process(pid uint32) (Proc, bool) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_VM_READ, false, pid)
	if err != nil {
		h, err = windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
		if err != nil {
			return Proc{}, false
		}
	}
	defer windows.CloseHandle(h)
	p := Proc{PID: int(pid)}
	var name [windows.MAX_PATH]uint16
	size := uint32(len(name))
	if windows.QueryFullProcessImageName(h, 0, &name[0], &size) == nil {
		p.Name = baseName(windows.UTF16ToString(name[:size]))
	}
	var c, e, k, u windows.Filetime
	if windows.GetProcessTimes(h, &c, &e, &k, &u) == nil {
		p.CPU = time.Duration(ft(k)+ft(u)) * 100
	}
	p.Memory = workingSet(h)
	return p, true
}

func workingSet(h windows.Handle) int64 {
	var m processMemoryCounters
	m.CB = uint32(unsafe.Sizeof(m))
	if r, _, _ := procGetProcessMemoryInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&m)), uintptr(m.CB)); r == 0 {
		return 0
	}
	return int64(m.WorkingSetSize)
}

func ft(f windows.Filetime) int64 { return int64(f.HighDateTime)<<32 | int64(f.LowDateTime) }

func baseName(path string) string {
	for i := len(path) - 1; i >= 0; i-- {
		if path[i] == '\\' || path[i] == '/' {
			return path[i+1:]
		}
	}
	return path
}

var sysMu sync.Mutex
var lastIdle, lastBusy int64

// System reports the PC's memory and CPU load. CPU load is measured between calls.
func System() SystemInfo {
	info := SystemInfo{Cores: runtime.NumCPU()}
	var m memoryStatusEx
	m.Length = uint32(unsafe.Sizeof(m))
	if r, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&m))); r != 0 {
		info.TotalMemory, info.FreeMemory = int64(m.TotalPhys), int64(m.AvailPhys)
	}
	var idle, kernel, user windows.Filetime
	if r, _, _ := procGetSystemTimes.Call(uintptr(unsafe.Pointer(&idle)), uintptr(unsafe.Pointer(&kernel)), uintptr(unsafe.Pointer(&user))); r != 0 {
		i, busy := ft(idle), ft(kernel)+ft(user)-ft(idle) // kernel time includes idle time
		sysMu.Lock()
		if lastBusy != 0 {
			di, db := i-lastIdle, busy-lastBusy
			if di+db > 0 {
				info.CPUPercent = 100 * float64(db) / float64(di+db)
			}
		}
		lastIdle, lastBusy = i, busy
		sysMu.Unlock()
	}
	info.SelfMemory = workingSet(windows.CurrentProcess())
	return info
}
