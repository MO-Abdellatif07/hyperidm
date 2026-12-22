package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"hyperidm/internal/engine"
	"hyperidm/internal/server"
	"hyperidm/internal/ui"
)

func main() {
	var (
		port        int
		headless    bool
		openBrowser bool
		minimized   bool
		dataDir     string
	)
	flag.IntVar(&port, "port", 16888, "HTTP listen port on 127.0.0.1")
	flag.BoolVar(&headless, "headless", false, "Run engine without opening a desktop window")
	flag.BoolVar(&openBrowser, "open-browser", false, "Open UI in the default web browser")
	flag.BoolVar(&minimized, "minimized", false, "Start silently minimized to the system tray (Windows)")
	flag.StringVar(&dataDir, "data-dir", "", "Override HyperIDM config/state directory")
	flag.Parse()

	var positionalURL string
	for _, arg := range flag.Args() {
		if parsed := parseCLIURLArg(arg); parsed != "" {
			positionalURL = parsed
			break
		}
	}

	// Single-instance check: if an instance is already running on 127.0.0.1:port, activate it and forward URL.
	if tryActivateExisting(port, positionalURL) {
		return
	}

	mgr, err := engine.NewManager(dataDir)
	if err != nil {
		log.Fatalf("HyperIDM failed to initialize engine: %v", err)
	}

	appCtx, appCancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer appCancel()

	shutdownCh := make(chan struct{})
	var shutdownOnce sync.Once
	triggerShutdown := func() {
		shutdownOnce.Do(func() {
			close(shutdownCh)
			appCancel()
		})
	}

	// Sync port setting if overridden via CLI flag
	snap := mgr.Snapshot()
	if snap.Settings.Port != port {
		s := snap.Settings
		s.Port = port
		mgr.UpdateSettings(s)
	}

	listenAddr := fmt.Sprintf("127.0.0.1:%d", port)
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		log.Fatalf("HyperIDM failed to bind %s: %v", listenAddr, err)
	}

	hooks := server.PlatformHooks{
		OpenFolder:        openFolderPlatform,
		OpenFile:          openFilePlatform,
		ActivateWindow:    func(u string) { activateWindowPlatform(u) },
		HideWindow:        hideWindowPlatform,
		OnSettingsChanged: func(s engine.Settings) { _ = syncAutoStartPlatform(s.LaunchOnWindowsStartup) },
		RequestShutdown:   triggerShutdown,
	}

	srv := server.NewServer(mgr, ui.StaticFS(), hooks, listenAddr)
	go func() {
		if err := (&http.Server{Handler: srv.Handler()}).Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Printf("HTTP server error: %v", err)
		}
	}()

	startPlatformClipboardMonitor(appCtx, mgr)
	if !headless {
		mgr.StartAutoUpdateChecker()
	}

	uiURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	if positionalURL != "" {
		uiURL += "/?add=" + url.QueryEscape(positionalURL)
	}

	runPlatformUI(appCtx, mgr, uiURL, headless, openBrowser, minimized, shutdownCh, triggerShutdown)

	// Clean shutdown: flush and close all .part file handles and save state.json
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	mgr.Shutdown()
}

func tryActivateExisting(port int, targetURL string) bool {
	client := &http.Client{Timeout: 450 * time.Millisecond}
	resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/api/health", port))
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}

	payload, _ := json.Marshal(map[string]string{"url": targetURL})
	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/api/window/activate", port), bytes.NewReader(payload))
	if err == nil {
		req.Header.Set("Content-Type", "application/json")
		if r2, err2 := client.Do(req); err2 == nil {
			_ = r2.Body.Close()
		}
	}
	return true
}

func parseCLIURLArg(raw string) string {
	s := strings.TrimSpace(raw)
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return s
	}
	if strings.HasPrefix(lower, "hyperidm://") {
		rest := strings.TrimSpace(s[len("hyperidm://"):])
		restLower := strings.ToLower(rest)
		if strings.HasPrefix(restLower, "http://") || strings.HasPrefix(restLower, "https://") {
			return rest
		}
		if u, err := url.Parse(s); err == nil {
			target := strings.TrimSpace(u.Query().Get("url"))
			targetLower := strings.ToLower(target)
			if strings.HasPrefix(targetLower, "http://") || strings.HasPrefix(targetLower, "https://") {
				return target
			}
		}
	}
	return ""
}
