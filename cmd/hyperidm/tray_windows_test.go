//go:build windows

package main

import (
	"runtime"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestNotifyIconDataWSize(t *testing.T) {
	if runtime.GOARCH == "amd64" {
		got := unsafe.Sizeof(notifyIconDataW{})
		if got != 976 {
			t.Fatalf("notifyIconDataW size = %d, want 976 on windows/amd64", got)
		}
	}
}

func TestCopyUTF16TerminationAndUnicode(t *testing.T) {
	var buf [8]uint16
	copyUTF16(buf[:], "Hi — Go!")
	if buf[len(buf)-1] != 0 {
		t.Fatalf("expected trailing NUL terminator")
	}
	got := windows.UTF16ToString(buf[:])
	if got != "Hi — Go" {
		t.Fatalf("unexpected truncated UTF-16 string: %q", got)
	}

	var big [16]uint16
	copyUTF16(big[:], strings.Repeat("a", 50))
	if big[len(big)-1] != 0 {
		t.Fatalf("expected NUL terminator on oversized input")
	}
	if len(windows.UTF16ToString(big[:])) != 15 {
		t.Fatalf("expected 15 runes after clamping, got %d", len(windows.UTF16ToString(big[:])))
	}
}
