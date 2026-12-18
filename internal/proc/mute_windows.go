//go:build windows

package proc

import (
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Jobs make no sound. Engines that can skip the audio device are told to (ENTRO_MUTE); for the rest (a Unity player
// in batch mode, a test that opens audio anyway) a watcher mutes the Windows audio session of every process in a
// running job's tree, a few times a second. Only those sessions: the person's own programs keep their sound.

// MuteEvery is how often running jobs' audio sessions are looked for. A new session can sound for up to this long.
var MuteEvery = 150 * time.Millisecond

var muter struct {
	sync.Mutex
	trees   map[*tree]bool
	running bool
}

// watchAudio adds a tree to the ones whose sound is muted, and starts the watcher when it isn't running.
func watchAudio(t *tree) {
	if t == nil {
		return
	}
	muter.Lock()
	defer muter.Unlock()
	if muter.trees == nil {
		muter.trees = map[*tree]bool{}
	}
	muter.trees[t] = true
	if !muter.running {
		muter.running = true
		go muteLoop()
	}
}

// unwatchAudio drops a tree; call it before the tree's job object closes.
func unwatchAudio(t *tree) {
	muter.Lock()
	delete(muter.trees, t)
	muter.Unlock()
}

// jobPIDs lists the processes of every watched tree; the loop stops when there are none.
func jobPIDs() (map[uint32]bool, bool) {
	muter.Lock()
	defer muter.Unlock()
	if len(muter.trees) == 0 {
		muter.running = false
		return nil, false
	}
	pids := map[uint32]bool{}
	for t := range muter.trees {
		for _, pid := range t.pids() {
			pids[pid] = true
		}
	}
	return pids, true
}

func muteLoop() {
	// COM wants the same thread for every call made through an apartment.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED); err == nil {
		defer windows.CoUninitialize()
	}
	for {
		pids, ok := jobPIDs()
		if !ok {
			return
		}
		MuteSessions(func(pid uint32) bool { return pids[pid] })
		time.Sleep(MuteEvery)
	}
}

// pids lists the processes in a tree's job object.
func (t *tree) pids() []uint32 {
	if t == nil || t.job == 0 {
		return nil
	}
	var list struct {
		Assigned, InList uint32
		IDs              [512]uintptr
	}
	if err := windows.QueryInformationJobObject(t.job, windows.JobObjectBasicProcessIdList,
		uintptr(unsafe.Pointer(&list)), uint32(unsafe.Sizeof(list)), nil); err != nil {
		return nil
	}
	out := make([]uint32, 0, list.InList)
	for _, id := range list.IDs[:min(int(list.InList), len(list.IDs))] {
		out = append(out, uint32(id))
	}
	return out
}

// Core Audio, called through its COM vtables.
var (
	ole32                = windows.NewLazySystemDLL("ole32.dll")
	procCoCreateInstance = ole32.NewProc("CoCreateInstance")

	clsidMMDeviceEnumerator  = windows.GUID{Data1: 0xBCDE0395, Data2: 0xE52F, Data3: 0x467C, Data4: [8]byte{0x8E, 0x3D, 0xC4, 0x57, 0x92, 0x91, 0x69, 0x2E}}
	iidIMMDeviceEnumerator   = windows.GUID{Data1: 0xA95664D2, Data2: 0x9614, Data3: 0x4F35, Data4: [8]byte{0xA7, 0x46, 0xDE, 0x8D, 0xB6, 0x36, 0x17, 0xE6}}
	iidIAudioSessionManager2 = windows.GUID{Data1: 0x77AA99A0, Data2: 0x1BD6, Data3: 0x484F, Data4: [8]byte{0x8B, 0xC7, 0x2C, 0x65, 0x4C, 0x9A, 0x9B, 0x6F}}
	iidIAudioSessionControl2 = windows.GUID{Data1: 0xBFB7FF88, Data2: 0x7239, Data3: 0x4FC9, Data4: [8]byte{0x8F, 0xA2, 0x07, 0xC9, 0x50, 0xBE, 0x9C, 0x6D}}
	iidISimpleAudioVolume    = windows.GUID{Data1: 0x87CE5498, Data2: 0x68D6, Data3: 0x44E5, Data4: [8]byte{0x92, 0x15, 0x6D, 0xA4, 0x7E, 0xF8, 0x83, 0xD8}}
)

const (
	eRender            = 0
	deviceStateActive  = 1
	clsctxAll          = 0x17
	vtblQueryInterface = 0
	vtblRelease        = 2
)

// comObject is what an interface pointer points at: a pointer to the interface's vtable.
type comObject struct{ vtbl *[32]uintptr }

// com is an interface pointer.
type com = *comObject

func call(c com, index int, args ...uintptr) uintptr {
	r, _, _ := syscall.SyscallN(c.vtbl[index], append([]uintptr{uintptr(unsafe.Pointer(c))}, args...)...)
	return r
}

func releaseCOM(c com) {
	if c != nil {
		call(c, vtblRelease)
	}
}

func query(c com, iid *windows.GUID) (com, bool) {
	var out com
	ok := call(c, vtblQueryInterface, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out))) == 0 && out != nil
	return out, ok
}

// AudioSession is one process's audio session on one output device.
type AudioSession struct {
	PID   uint32
	Muted bool
}

// MuteSessions mutes the audio session of every process mute accepts, on every active output device, and returns
// what it saw (each session's mute state after the call). The calling thread must have COM initialised.
func MuteSessions(mute func(pid uint32) bool) []AudioSession {
	var seen []AudioSession
	var enumerator com
	if r, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidMMDeviceEnumerator)), 0, clsctxAll,
		uintptr(unsafe.Pointer(&iidIMMDeviceEnumerator)), uintptr(unsafe.Pointer(&enumerator))); r != 0 || enumerator == nil {
		return nil
	}
	defer releaseCOM(enumerator)
	var devices com
	if call(enumerator, 3, eRender, deviceStateActive, uintptr(unsafe.Pointer(&devices))) != 0 || devices == nil { // EnumAudioEndpoints
		return nil
	}
	defer releaseCOM(devices)
	var count uint32
	call(devices, 3, uintptr(unsafe.Pointer(&count))) // GetCount
	for i := uint32(0); i < count; i++ {
		var device com
		if call(devices, 4, uintptr(i), uintptr(unsafe.Pointer(&device))) != 0 || device == nil { // Item
			continue
		}
		var manager com
		if call(device, 3, uintptr(unsafe.Pointer(&iidIAudioSessionManager2)), clsctxAll, 0, uintptr(unsafe.Pointer(&manager))) == 0 && manager != nil { // Activate
			seen = append(seen, muteDeviceSessions(manager, mute)...)
			releaseCOM(manager)
		}
		releaseCOM(device)
	}
	return seen
}

func muteDeviceSessions(manager com, mute func(pid uint32) bool) []AudioSession {
	var seen []AudioSession
	var sessions com
	if call(manager, 5, uintptr(unsafe.Pointer(&sessions))) != 0 || sessions == nil { // GetSessionEnumerator
		return nil
	}
	defer releaseCOM(sessions)
	var count int32
	call(sessions, 3, uintptr(unsafe.Pointer(&count))) // GetCount
	for i := int32(0); i < count; i++ {
		var control com
		if call(sessions, 4, uintptr(i), uintptr(unsafe.Pointer(&control))) != 0 || control == nil { // GetSession
			continue
		}
		if control2, ok := query(control, &iidIAudioSessionControl2); ok {
			var pid uint32
			call(control2, 14, uintptr(unsafe.Pointer(&pid))) // GetProcessId
			if volume, ok := query(control, &iidISimpleAudioVolume); ok {
				var muted int32
				call(volume, 6, uintptr(unsafe.Pointer(&muted))) // GetMute
				if muted == 0 && pid != 0 && mute(pid) {
					if call(volume, 5, 1, 0) == 0 { // SetMute(TRUE, NULL)
						muted = 1
					}
				}
				seen = append(seen, AudioSession{PID: pid, Muted: muted != 0})
				releaseCOM(volume)
			}
			releaseCOM(control2)
		}
		releaseCOM(control)
	}
	return seen
}
