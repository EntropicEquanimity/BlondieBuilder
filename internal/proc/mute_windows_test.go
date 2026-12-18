//go:build windows

package proc

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine"
)

// silentWAV is seconds of 8 kHz, 8-bit mono silence: it opens an audio session without making a sound.
func silentWAV(seconds int) []byte {
	data := bytes.Repeat([]byte{128}, 8000*seconds)
	var b bytes.Buffer
	b.WriteString("RIFF")
	binary.Write(&b, binary.LittleEndian, uint32(36+len(data)))
	b.WriteString("WAVEfmt ")
	for _, v := range []any{uint32(16), uint16(1), uint16(1), uint32(8000), uint32(8000), uint16(1), uint16(8)} {
		binary.Write(&b, binary.LittleEndian, v)
	}
	b.WriteString("data")
	binary.Write(&b, binary.LittleEndian, uint32(len(data)))
	b.Write(data)
	return b.Bytes()
}

// A job that plays sound is muted, and only its own audio session.
func TestJobAudioIsMuted(t *testing.T) {
	dir := t.TempDir()
	wav := filepath.Join(dir, "silence.wav")
	os.WriteFile(wav, silentWAV(4), 0o644)
	pidFile := filepath.Join(dir, "pid.txt")
	script := "Set-Content -Path '" + pidFile + "' -Value $PID; (New-Object Media.SoundPlayer '" + wav + "').PlaySync()"

	var out bytes.Buffer
	r := &Runner{Log: &out}
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Run(context.Background(), engine.Command{Path: "powershell", Args: []string{"-NoProfile", "-NonInteractive", "-Command", script}, Dir: dir})
	}()

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED)
	defer windows.CoUninitialize()

	deadline := time.Now().Add(8 * time.Second)
	var pid uint32
	for time.Now().Before(deadline) && pid == 0 {
		if b, err := os.ReadFile(pidFile); err == nil {
			if n, err := strconv.Atoi(strings.TrimFunc(string(b), func(r rune) bool { return r == 0xFEFF || r <= 32 })); err == nil {
				pid = uint32(n)
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatalf("the job never started: %s", out.String())
	}
	sawSession := false
	for time.Now().Before(deadline) {
		for _, s := range MuteSessions(func(uint32) bool { return false }) { // look only
			if s.PID == pid {
				sawSession = true
				if s.Muted {
					<-done
					return
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	<-done
	if !sawSession {
		t.Skip("no audio session appeared (no output device?)")
	}
	t.Fatal("the job's audio session was never muted")
}

// Every process a job starts is told to keep quiet.
func TestJobsGetEntroMute(t *testing.T) {
	var out bytes.Buffer
	r := &Runner{Log: io.MultiWriter(&out)}
	if _, err := r.Run(context.Background(), engine.Command{Path: "cmd", Args: []string{"/c", "echo mute=%ENTRO_MUTE%"}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "mute=1") {
		t.Fatalf("output = %s", out.String())
	}
}
