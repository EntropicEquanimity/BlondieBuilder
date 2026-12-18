package logmask

import (
	"bytes"
	"strings"
	"testing"
)

func TestMasksAcrossWrites(t *testing.T) {
	var out bytes.Buffer
	w := New(&out, []string{"hunter22", "ab"})
	w.Write([]byte("password is hun"))
	w.Write([]byte("ter22\nab stays\ntail hunter22"))
	w.Close()
	want := "password is ****\nab stays\ntail ****"
	if out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
}

func TestLongestFirst(t *testing.T) {
	if got := String("token=abcdef", []string{"abc", "abcdef"}); got != "token=****" {
		t.Fatalf("got %q", got)
	}
}

func TestASecretAcrossTheLongLineFlushIsMasked(t *testing.T) {
	const secret = "sk-SECRET-0123456789"
	for _, at := range []int{maxLine - 5, maxLine - len(secret) + 1, maxLine, maxLine + 3} {
		var out strings.Builder
		w := New(&out, []string{secret})
		line := strings.Repeat("a", at) + secret + strings.Repeat("b", 100)
		for i := 0; i < len(line); i += 1000 { // written in pieces, as a process would
			w.Write([]byte(line[i:min(i+1000, len(line))]))
		}
		w.Close()
		if strings.Contains(out.String(), "SECRET") || !strings.Contains(out.String(), Mask) || out.Len() != len(line)-len(secret)+len(Mask) {
			t.Fatalf("secret at %d leaked or text lost (len %d)", at, out.Len())
		}
	}
}
