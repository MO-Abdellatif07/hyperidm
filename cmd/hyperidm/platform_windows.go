//go:build windows

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/jchv/go-webview2"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"hyperidm/internal/engine"
)

var (
	user32                     = windows.NewLazySystemDLL("user32.dll")
	kernel32                   = windows.NewLazySystemDLL("kernel32.dll")
	procShowWindow             = user32.NewProc("ShowWindow")
	procSetForegroundWindow    = user32.NewProc("SetForegroundWindow")
	procIsClipboardFormatAvail = user32.NewProc("IsClipboardFormatAvailable")
	procOpenClipboard          = user32.NewProc("OpenClipboard")
	procGetClipboardData       = user32.NewProc("GetClipboardData")
	procCloseClipboard         = user32.NewProc("CloseClipboard")
	procGlobalLock             = kernel32.NewProc("GlobalLock")
	procGlobalUnlock           = kernel32.NewProc("GlobalUnlock")
	procGlobalSize             = kernel32.NewProc("GlobalSize")
	procRtlMoveMemory          = kernel32.NewProc("RtlMoveMemory")

	winMu   sync.Mutex
	mainWin webview2.WebView
)

const (
	cfUnicodeText = 13
	swRestore     = 9
)

func runPlatformUI(ctx context.Context, uiURL string, headless bool, openBrowser bool, shutdownCh <-chan struct{}, triggerShutdown func()) {
	if headless {
		select {
		case <-ctx.Done():
		case <-shutdownCh:
		}
		return
	}

	if openBrowser {
		_ = exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", uiURL).Start()
		select {
		case <-ctx.Done():
		case <-shutdownCh:
		}
		return
	}

	dataPath := ""
	if localApp := os.Getenv("LOCALAPPDATA"); localApp != "" {
		dataPath = filepath.Join(localApp, "HyperIDM", "WebView2")
	} else if uc, err := os.UserConfigDir(); err == nil {
		dataPath = filepath.Join(uc, "HyperIDM", "WebView2")
	}
	if dataPath != "" {
		_ = os.MkdirAll(dataPath, 0755)
	}

	w := webview2.NewWithOptions(webview2.WebViewOptions{
		Debug:     false,
		AutoFocus: true,
		DataPath:  dataPath,
		WindowOptions: webview2.WindowOptions{
			Title:  "HyperIDM — Multi-Connection Download Manager",
			Width:  1280,
			Height: 820,
			Center: true,
		},
	})

	if w != nil {
		winMu.Lock()
		mainWin = w
		winMu.Unlock()

		w.SetSize(940, 600, webview2.HintMin)
		w.Navigate(uiURL)

		go func() {
			select {
			case <-ctx.Done():
			case <-shutdownCh:
			}
			w.Dispatch(func() {
				w.Terminate()
			})
		}()

		w.Run()

		winMu.Lock()
		mainWin = nil
		winMu.Unlock()
		triggerShutdown()
		return
	}

	// Fallback: launch Edge / Chrome in chromeless --app mode if WebView2 runtime is absent
	if browserExe := findChromiumAppBrowser(); browserExe != "" {
		cmd := exec.Command(browserExe, "--app="+uiURL)
		if err := cmd.Start(); err == nil {
			go func() {
				_ = cmd.Wait()
				triggerShutdown()
			}()
			select {
			case <-ctx.Done():
			case <-shutdownCh:
			}
			return
		}
	}

	// Final fallback: open in default browser
	_ = exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", uiURL).Start()
	select {
	case <-ctx.Done():
	case <-shutdownCh:
	}
}

func findChromiumAppBrowser() string {
	candidates := []string{
		filepath.Join(os.Getenv("ProgramFiles(x86)"), "Microsoft", "Edge", "Application", "msedge.exe"),
		filepath.Join(os.Getenv("ProgramFiles"), "Microsoft", "Edge", "Application", "msedge.exe"),
		filepath.Join(os.Getenv("ProgramFiles"), "Google", "Chrome", "Application", "chrome.exe"),
		filepath.Join(os.Getenv("ProgramFiles(x86)"), "Google", "Chrome", "Application", "chrome.exe"),
		filepath.Join(os.Getenv("LOCALAPPDATA"), "Google", "Chrome", "Application", "chrome.exe"),
	}
	for _, p := range candidates {
		if p != "" {
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
	}
	for _, name := range []string{"msedge.exe", "chrome.exe"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	return ""
}

func activateWindowPlatform(_ string) {
	winMu.Lock()
	w := mainWin
	winMu.Unlock()
	if w == nil {
		return
	}
	w.Dispatch(func() {
		hwnd := uintptr(w.Window())
		if hwnd != 0 {
			_, _, _ = procShowWindow.Call(hwnd, swRestore)
			_, _, _ = procSetForegroundWindow.Call(hwnd)
		}
	})
}

func openFolderPlatform(targetPath string) error {
	clean := filepath.Clean(targetPath)
	if info, err := os.Stat(clean); err == nil && !info.IsDir() {
		cmd := exec.Command("explorer.exe", "/select,"+clean)
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: false}
		return cmd.Start()
	}
	dir := clean
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		dir = filepath.Dir(clean)
	}
	return exec.Command("explorer.exe", dir).Start()
}

func openFilePlatform(targetPath string) error {
	clean := filepath.Clean(targetPath)
	return exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", clean).Start()
}

func startPlatformClipboardMonitor(ctx context.Context, mgr *engine.Manager) {
	go func() {
		var lastText string
		ticker := time.NewTicker(1500 * time.Millisecond)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				snap := mgr.Snapshot()
				if !snap.Settings.ClipboardMonitor {
					continue
				}
				txt, ok := readClipboardTextSafe()
				if !ok || txt == "" || txt == lastText {
					continue
				}
				lastText = txt
				if (strings.HasPrefix(txt, "http://") || strings.HasPrefix(txt, "https://")) && !strings.ContainsAny(txt, " \t\r\n") {
					if mgr.IsMonitoredDownloadURL(txt) {
						mgr.BroadcastEvent(engine.Event{
							Type: "clipboard_url",
							Data: map[string]string{"url": txt},
						})
					}
				}
			}
		}
	}()
}

func readClipboardTextSafe() (string, bool) {
	avail, _, _ := procIsClipboardFormatAvail.Call(cfUnicodeText)
	if avail == 0 {
		return "", false
	}
	opened, _, _ := procOpenClipboard.Call(0)
	if opened == 0 {
		return "", false
	}
	defer procCloseClipboard.Call()

	hMem, _, _ := procGetClipboardData.Call(cfUnicodeText)
	if hMem == 0 {
		return "", false
	}
	byteSize, _, _ := procGlobalSize.Call(hMem)
	if byteSize < 2 {
		return "", false
	}
	if byteSize > 64*1024 {
		byteSize = 64 * 1024
	}
	ptr, _, _ := procGlobalLock.Call(hMem)
	if ptr == 0 {
		return "", false
	}
	defer procGlobalUnlock.Call(hMem)

	buf := make([]uint16, byteSize/2)
	_, _, _ = procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&buf[0])), ptr, uintptr(len(buf)*2))
	text := windows.UTF16ToString(buf)
	return strings.TrimSpace(text), true
}

func syncAutoStartPlatform(enabled bool) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Run`, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()

	if !enabled {
		err := k.DeleteValue("HyperIDM")
		if err == registry.ErrNotExist {
			return nil
		}
		return err
	}

	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return k.SetStringValue("HyperIDM", fmt.Sprintf(`"%s" --headless`, exe))
}
