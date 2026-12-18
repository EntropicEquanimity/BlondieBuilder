package agent

import (
	"github.com/EntropicEquanimity/BlondieBuilder/internal/usage"
)

// ResourcesInfo is the PC's memory and CPU and what each running job's processes use, for agents deciding
// whether to start another build now.
type ResourcesInfo struct {
	FreeMB     int64         `json:"freeMB"`
	TotalMB    int64         `json:"totalMB"`
	CPUPercent int           `json:"cpuPercent"`
	SelfMB     int64         `json:"blondieBuilderMB"`
	Jobs       []LiveJobInfo `json:"running,omitempty"`
}

// LiveJobInfo is one running job's processes.
type LiveJobInfo struct {
	Project   string     `json:"project"`
	Job       int        `json:"job"`
	Stage     string     `json:"stage,omitempty"`
	MemoryMB  int64      `json:"memoryMB"`
	Processes []ProcInfo `json:"processes,omitempty"`
}

// ProcInfo is one process.
type ProcInfo struct {
	Name       string `json:"name"`
	MemoryMB   int64  `json:"memoryMB"`
	CPUSeconds int    `json:"cpuSeconds"`
}

// Resources reports the PC and the running jobs. Only processes using at least 20 MB are listed, to keep the
// answer short.
func (s *Service) Resources() ResourcesInfo {
	sys := usage.Latest()
	info := ResourcesInfo{FreeMB: sys.FreeMemory >> 20, TotalMB: sys.TotalMemory >> 20, CPUPercent: int(sys.CPUPercent + 0.5),
		SelfMB: sys.SelfMemory >> 20}
	if s.Exec == nil {
		return info
	}
	names := map[int64]string{}
	if list, err := s.Store.ListProjects(); err == nil {
		for _, p := range list {
			names[p.ID] = p.Name
		}
	}
	for _, j := range s.Exec.Live() {
		lj := LiveJobInfo{Project: names[j.ProjectID], Job: j.Number, Stage: j.Stage, MemoryMB: j.Memory >> 20}
		for _, p := range j.Processes {
			if p.Memory >= 20<<20 {
				lj.Processes = append(lj.Processes, ProcInfo{Name: p.Name, MemoryMB: p.Memory >> 20, CPUSeconds: int(p.CPU.Seconds())})
			}
		}
		info.Jobs = append(info.Jobs, lj)
	}
	return info
}
