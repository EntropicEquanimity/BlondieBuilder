// Package logmask hides credential values in log output.
package logmask

import (
	"bytes"
	"io"
	"sort"
	"sync"
)

// Mask is what a hidden value becomes.
const Mask = "****"

// Writer masks secret values line by line, so a value split across two writes is still caught. Close flushes a
// final line without a newline.
type Writer struct {
	mu      sync.Mutex
	out     io.Writer
	secrets [][]byte
	buf     []byte
}

// New returns a masking writer. Values shorter than 3 bytes are ignored: masking them would garble the log.
func New(out io.Writer, values []string) *Writer {
	w := &Writer{out: out}
	w.Add(values...)
	return w
}

// Add masks more values from now on.
func (w *Writer) Add(values ...string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, v := range values {
		if len(v) >= 3 {
			w.secrets = append(w.secrets, []byte(v))
		}
	}
	// Longest first, so a value containing another is masked whole.
	sort.Slice(w.secrets, func(i, j int) bool { return len(w.secrets[i]) > len(w.secrets[j]) })
}

func (w *Writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			break
		}
		if _, err := w.out.Write(w.mask(w.buf[:i+1])); err != nil {
			return 0, err
		}
		w.buf = w.buf[i+1:]
	}
	// Keep memory bounded when a process writes a huge line without newlines.
	if len(w.buf) > maxLine {
		cut := w.safeCut()
		if _, err := w.out.Write(w.mask(w.buf[:cut])); err != nil {
			return 0, err
		}
		w.buf = append(w.buf[:0], w.buf[cut:]...)
	}
	return len(p), nil
}

// maxLine is how much of a line without a newline is held before part of it is written.
const maxLine = 64 * 1024

// safeCut is where a long buffer can be split without cutting a secret in two: it holds back the last
// (longest secret - 1) bytes, which may be the start of a secret still being written, and moves the cut back
// to the start of any secret that crosses it.
func (w *Writer) safeCut() int {
	longest := 0
	for _, s := range w.secrets {
		longest = max(longest, len(s))
	}
	cut := len(w.buf) - max(longest-1, 0)
	for moved := true; moved; {
		moved = false
		for _, s := range w.secrets {
			for i := max(cut-len(s)+1, 0); i < cut; i++ {
				if bytes.HasPrefix(w.buf[i:], s) {
					cut, moved = i, true
					break
				}
			}
		}
	}
	return cut
}

// Close flushes what is left.
func (w *Writer) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) == 0 {
		return nil
	}
	_, err := w.out.Write(w.mask(w.buf))
	w.buf = w.buf[:0]
	return err
}

func (w *Writer) mask(line []byte) []byte {
	out := line
	for _, s := range w.secrets {
		if bytes.Contains(out, s) {
			out = bytes.ReplaceAll(out, s, []byte(Mask))
		}
	}
	return out
}

// String masks values in a single string.
func String(s string, values []string) string {
	var b bytes.Buffer
	w := New(&b, values)
	w.Write([]byte(s))
	w.Close()
	return b.String()
}
