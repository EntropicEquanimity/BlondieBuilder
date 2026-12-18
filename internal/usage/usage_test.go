package usage

import (
	"testing"
	"time"
)

func TestMeterCountsCPUGrowthAndPeakMemory(t *testing.T) {
	m := NewMeter()
	m.Add(1, Sample{CPU: 2 * time.Second, Memory: 100, Processes: []Proc{{PID: 1, Name: "Unity.exe", Memory: 100, CPU: 2 * time.Second}}})
	m.Add(2, Sample{CPU: time.Second, Memory: 50, Processes: []Proc{{PID: 2, Name: "dotnet.exe", Memory: 50}}})
	m.Add(1, Sample{CPU: 5 * time.Second, Memory: 80, Processes: []Proc{{PID: 1, Name: "Unity.exe", Memory: 80, CPU: 5 * time.Second}}})
	s := m.Summary()
	if s.CPU != 6*time.Second { // 5 from tree 1 (cumulative), 1 from tree 2
		t.Fatalf("CPU = %v", s.CPU)
	}
	if s.PeakMemory != 150 { // both trees alive at once
		t.Fatalf("peak = %d", s.PeakMemory)
	}
	if s.Top[0].Name != "Unity.exe" || s.Top[0].Memory != 100 || s.Top[0].CPU != 5*time.Second {
		t.Fatalf("top = %+v", s.Top)
	}
	m.Done(2)
	if _, total := m.Now(); total != 80 {
		t.Fatalf("memory in use now = %d", total)
	}
	m.Reset()
	if s := m.Summary(); s.CPU != 0 || s.PeakMemory != 0 || len(s.Top) != 0 {
		t.Fatalf("after reset = %+v", s)
	}
	m.Add(1, Sample{CPU: 6 * time.Second, Memory: 80}) // a tree still running keeps reporting: only growth counts
	if s := m.Summary(); s.CPU != time.Second {
		t.Fatalf("CPU after reset = %v", s.CPU)
	}
}

func TestSystemReportsThePC(t *testing.T) {
	s := System()
	if s.Cores <= 0 {
		t.Fatalf("cores = %d", s.Cores)
	}
}
