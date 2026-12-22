//go:build !windows

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"hyperidm/internal/engine"
)

func runPlatformUI(ctx context.Context, _ *engine.Manager, uiURL string, headless bool, openBrowser bool, _ bool, shutdownCh <-chan struct{}, _ func()) {
	if !headless && openBrowser {
		_ = openURLPlatform(uiURL)
	}
	select {
	case <-ctx.Done():
	case <-shutdownCh:
	}
}

func activateWindowPlatform(_ string) {}

func hideWindowPlatform() {}

func openURLPlatform(u string) error {
	if runtime.GOOS == "darwin" {
		return exec.Command("open", u).Start()
	}
	return exec.Command("xdg-open", u).Start()
}

func openFolderPlatform(targetPath string) error {
	clean := filepath.Clean(targetPath)
	dir := clean
	if info, err := os.Stat(clean); err != nil || !info.IsDir() {
		dir = filepath.Dir(clean)
	}
	return openURLPlatform(dir)
}

func openFilePlatform(targetPath string) error {
	return openURLPlatform(filepath.Clean(targetPath))
}

func startPlatformClipboardMonitor(_ context.Context, _ *engine.Manager) {}

func syncAutoStartPlatform(_ bool) error { return nil }
