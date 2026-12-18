package unity

import (
	"path/filepath"
	"strings"
	"time"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine"
)

// Unity compiles scripts through Roslyn's shared compiler server (VBCSCompiler). There is one server per Windows
// user and Unity install, reached over a named pipe, so a batch run joins whatever server is already up. A server
// started by a Unity that ran in a restricted context (an AI agent's sandbox, for example) cannot read BlondieBuilder's
// workspace, and every compile routed through it fails with "error CS2011: Error opening response file". Servers that
// BlondieBuilder's own Unity starts end with the job (proc's job object), so a stray one always came from elsewhere.
// Before each Unity run, BlondieBuilder stops the strays and leaves the servers of open Editors alone.

// procInfo is one running process, as far as the stray check needs it.
type procInfo struct {
	PID, PPID uint32
	Exe       string    // full path of the executable
	Cmd       string    // command line
	Started   time.Time // zero when unknown
}

// listProcesses and stopProcess are the OS side (compilerserver_windows.go); tests leave them alone and call
// strayServers directly.
var (
	listProcesses = osListProcesses
	stopProcess   = osStopProcess
)

// strayServers picks the compiler servers of the Unity install holding editorExe that no open Editor owns:
//   - a server whose Unity is gone (its parent exited),
//   - a server owned by a batch-mode Unity outside workspaces (another tool's or agent's run).
//
// Servers owned by an interactive Editor, or by a batch Unity working in workspaces (another BlondieBuilder job),
// are kept.
func strayServers(procs []procInfo, editorExe, workspaces string) []procInfo {
	root := strings.ToLower(filepath.Clean(filepath.Dir(editorExe))) + string(filepath.Separator)
	byPID := make(map[uint32]procInfo, len(procs))
	for _, p := range procs {
		byPID[p.PID] = p
	}
	ws := strings.ToLower(filepath.Clean(workspaces))
	var out []procInfo
	slashed := strings.ReplaceAll(root, `\`, "/")
	for _, p := range procs {
		cmd := strings.ToLower(p.Cmd)
		if !strings.Contains(cmd, "vbcscompiler") {
			continue
		}
		// The server may run on Unity's own dotnet or on the system's one, loading Unity's VBCSCompiler.dll.
		if !strings.HasPrefix(strings.ToLower(filepath.Clean(p.Exe)), root) &&
			!strings.Contains(cmd, root) && !strings.Contains(strings.ReplaceAll(cmd, `\`, "/"), slashed) {
			continue
		}
		owner, ok := owningUnity(p, byPID)
		if ok {
			cmd := strings.ToLower(owner.Cmd)
			if !strings.Contains(cmd, "-batchmode") {
				continue // an open Editor's server
			}
			if ws != "." && ws != "" && strings.Contains(strings.ReplaceAll(cmd, "/", `\`), strings.ReplaceAll(ws, "/", `\`)) {
				continue // another BlondieBuilder job's
			}
		}
		out = append(out, p)
	}
	return out
}

// owningUnity walks up from p to the first Unity.exe ancestor. A parent that started after its child is a reused
// process id, not the real parent.
func owningUnity(p procInfo, byPID map[uint32]procInfo) (procInfo, bool) {
	child := p
	for i := 0; i < 4; i++ {
		parent, ok := byPID[child.PPID]
		if !ok || parent.PID == child.PID {
			return procInfo{}, false
		}
		if !parent.Started.IsZero() && !child.Started.IsZero() && parent.Started.After(child.Started) {
			return procInfo{}, false
		}
		if strings.EqualFold(filepath.Base(parent.Exe), "Unity.exe") || strings.EqualFold(filepath.Base(parent.Exe), "Unity") {
			return parent, true
		}
		child = parent
	}
	return procInfo{}, false
}

// stopStrayCompilerServers stops the stray servers before a Unity run and notes each one in the job log.
func stopStrayCompilerServers(job engine.Job, editorExe string) {
	procs, err := listProcesses()
	if err != nil || len(procs) == 0 {
		return
	}
	for _, p := range strayServers(procs, editorExe, filepath.Dir(job.ProjectDir)) {
		if err := stopProcess(p.PID); err != nil {
			job.Logf("warning: could not stop a stray C# compiler server (PID %d): %v", p.PID, err)
			continue
		}
		job.Logf("Stopped a stray C# compiler server (PID %d) left by another Unity run; it would fail this run's compile.", p.PID)
	}
}
