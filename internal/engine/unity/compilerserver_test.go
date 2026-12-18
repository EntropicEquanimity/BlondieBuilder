package unity

import (
	"testing"
	"time"
)

func TestStrayServers(t *testing.T) {
	const editor = `C:\Program Files\Unity\Hub\Editor\6000.6.3f1\Editor\Unity.exe`
	const dotnet = `C:\Program Files\Unity\Hub\Editor\6000.6.3f1\Editor\Data\DotNetSdk\dotnet.exe`
	const other = `C:\Program Files\Unity\Hub\Editor\6000.3.1f1\Editor\Data\DotNetSdk\dotnet.exe`
	const ws = `C:\Users\me\AppData\Local\BlondieBuilder\workspaces`
	server := `"` + dotnet + `" "C:/Program Files/Unity/Hub/Editor/6000.6.3f1/Editor/Data/DotNetSdk/sdk/8.0.318/Roslyn/bincore/VBCSCompiler.dll" -pipename:abc`
	t0 := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }

	procs := []procInfo{
		{PID: 10, PPID: 1, Exe: editor, Cmd: `"` + editor + `" -projectpath D:\Games\Open -useHub`, Started: at(0)},
		{PID: 11, PPID: 10, Exe: dotnet, Cmd: server, Started: at(1)}, // the open Editor's: kept
		{PID: 20, PPID: 1, Exe: editor, Cmd: `"` + editor + `" -batchmode -projectPath D:\Games\Agent -runTests`, Started: at(2)},
		{PID: 21, PPID: 20, Exe: dotnet, Cmd: server, Started: at(3)}, // another tool's batch run: stray
		{PID: 31, PPID: 30, Exe: dotnet, Cmd: server, Started: at(4)}, // its Unity is gone: stray
		{PID: 40, PPID: 1, Exe: editor, Cmd: `"` + editor + `" -batchmode -projectPath ` + ws + `\3-other -runTests`, Started: at(5)},
		{PID: 41, PPID: 40, Exe: dotnet, Cmd: server, Started: at(6)}, // another BlondieBuilder job's: kept
		{PID: 50, PPID: 1, Exe: editor, Cmd: `"` + editor + `" -projectpath D:\Games\Late`, Started: at(9)},
		{PID: 51, PPID: 50, Exe: dotnet, Cmd: server, Started: at(8)},                                         // parent id reused by a later process: stray
		{PID: 60, PPID: 1, Exe: other, Cmd: `"` + other + `" VBCSCompiler.dll`, Started: at(7)},               // other Unity install: ignored
		{PID: 70, PPID: 20, Exe: dotnet, Cmd: `"` + dotnet + `" exec csc.dll /shared @x.rsp`, Started: at(7)}, // a compile, not a server
	}
	const sysDotnet = `C:\Program Files\dotnet\dotnet.exe`
	procs = append(procs,
		// the system dotnet hosting Unity's VBCSCompiler.dll, orphaned: stray
		procInfo{PID: 81, PPID: 80, Exe: sysDotnet, Cmd: `"` + sysDotnet + `" exec "C:\Program Files\Unity\Hub\Editor\6000.6.3f1\Editor\Data\DotNetSdk\sdk\8.0.318\Roslyn\bincore\VBCSCompiler.dll" -pipename:abc`, Started: at(10)},
		// the system dotnet running some other app's compiler server: ignored
		procInfo{PID: 91, PPID: 90, Exe: sysDotnet, Cmd: `"` + sysDotnet + `" "C:\Program Files\dotnet\sdk\9.0.100\Roslyn\bincore\VBCSCompiler.dll"`, Started: at(11)},
	)
	got := strayServers(procs, editor, ws)
	want := []uint32{21, 31, 51, 81}
	if len(got) != len(want) {
		t.Fatalf("got %d strays %v, want %v", len(got), got, want)
	}
	for i, p := range got {
		if p.PID != want[i] {
			t.Errorf("stray %d: PID %d, want %d", i, p.PID, want[i])
		}
	}
}
