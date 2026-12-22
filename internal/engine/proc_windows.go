//go:build windows

package engine

import (
	"os/exec"
	"syscall"
)

// configureSubprocess prevents console windows from flashing when invoking yt-dlp or ffmpeg on Windows.
func configureSubprocess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
}
