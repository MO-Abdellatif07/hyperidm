//go:build !windows

package engine

import "os/exec"

func configureSubprocess(_ *exec.Cmd) {}
