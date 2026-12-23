package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"hyperidm/internal/engine"
)

// PlatformHooks connects HTTP actions to OS-specific window/explorer/startup integration.
type PlatformHooks struct {
	OpenFolder        func(targetPath string) error
	OpenFile          func(targetPath string) error
	ActivateWindow    func(url string)
	HideWindow        func()
	OnSettingsChanged func(s engine.Settings)
	RequestShutdown   func()
}

// Server exposes the HyperIDM REST + SSE API and embedded desktop SPA.
type Server struct {
	mgr    *engine.Manager
	uiFS   fs.FS
	hooks  PlatformHooks
	mux    *http.ServeMux
	srv    *http.Server
	addr   string
}

// NewServer constructs a configured HTTP handler for HyperIDM.
func NewServer(mgr *engine.Manager, uiFS fs.FS, hooks PlatformHooks, listenAddr string) *Server {
	s := &Server{
		mgr:   mgr,
		uiFS:  uiFS,
		hooks: hooks,
		mux:   http.NewServeMux(),
		addr:  listenAddr,
	}
	s.registerRoutes()
	s.srv = &http.Server{
		Addr:              listenAddr,
		Handler:           s.corsMiddleware(s.mux),
		ReadHeaderTimeout: 10 * time.Second,
	}
	return s
}

// Handler returns the root HTTP handler (useful for httptest).
func (s *Server) Handler() http.Handler {
	return s.corsMiddleware(s.mux)
}

// ListenAndServe starts serving until Shutdown or error.
func (s *Server) ListenAndServe() error {
	return s.srv.ListenAndServe()
}

// Serve accepts incoming connections on ln until Shutdown or error.
func (s *Server) Serve(ln net.Listener) error {
	return s.srv.Serve(ln)
}

// Shutdown gracefully closes the HTTP server.
func (s *Server) Shutdown(ctx context.Context) error {
	return s.srv.Shutdown(ctx)
}

func (s *Server) corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin == "" ||
			strings.HasPrefix(origin, "http://127.0.0.1") ||
			strings.HasPrefix(origin, "http://localhost") ||
			strings.HasPrefix(origin, "chrome-extension://") ||
			strings.HasPrefix(origin, "moz-extension://") ||
			strings.HasPrefix(origin, "extension://") {
			if origin != "" {
				w.Header().Set("Access-Control-Allow-Origin", origin)
			} else {
				w.Header().Set("Access-Control-Allow-Origin", "*")
			}
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Requested-With")
		}

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("GET /api/health", s.handleHealth)
	s.mux.HandleFunc("GET /api/events", s.handleEvents)
	s.mux.HandleFunc("GET /api/state", s.handleState)
	s.mux.HandleFunc("POST /api/probe", s.handleProbe)
	s.mux.HandleFunc("POST /api/video/probe", s.handleVideoProbe)
	s.mux.HandleFunc("GET /api/toolchain", s.handleToolchainStatus)
	s.mux.HandleFunc("POST /api/toolchain/install", s.handleToolchainInstall)
	s.mux.HandleFunc("GET /api/updates", s.handleGetUpdates)
	s.mux.HandleFunc("POST /api/updates/check", s.handleCheckUpdates)
	s.mux.HandleFunc("POST /api/updates/download", s.handleDownloadUpdate)

	s.mux.HandleFunc("POST /api/downloads", s.handleAddDownload)
	s.mux.HandleFunc("POST /api/downloads/batch", s.handleBatchDownloads)
	s.mux.HandleFunc("POST /api/downloads/playlist", s.handlePlaylistDownloads)
	s.mux.HandleFunc("POST /api/downloads/bulk", s.handleBulkAction)
	s.mux.HandleFunc("GET /api/downloads/{id}", s.handleGetDownload)
	s.mux.HandleFunc("POST /api/downloads/{id}/pause", s.handlePauseDownload)
	s.mux.HandleFunc("POST /api/downloads/{id}/resume", s.handleResumeDownload)
	s.mux.HandleFunc("POST /api/downloads/{id}/cancel", s.handleCancelDownload)
	s.mux.HandleFunc("POST /api/downloads/{id}/retry", s.handleRetryDownload)
	s.mux.HandleFunc("POST /api/downloads/{id}/refresh-url", s.handleRefreshURL)
	s.mux.HandleFunc("POST /api/downloads/{id}/checksum", s.handleChecksum)
	s.mux.HandleFunc("POST /api/downloads/{id}/open-file", s.handleOpenFile)
	s.mux.HandleFunc("POST /api/downloads/{id}/open-folder", s.handleOpenFolder)
	s.mux.HandleFunc("DELETE /api/downloads/{id}", s.handleDeleteDownload)

	s.mux.HandleFunc("POST /api/grabber", s.handleGrabber)

	s.mux.HandleFunc("GET /api/queues", s.handleGetQueues)
	s.mux.HandleFunc("POST /api/queues", s.handleUpsertQueue)
	s.mux.HandleFunc("PUT /api/queues/{id}", s.handleUpsertQueue)
	s.mux.HandleFunc("DELETE /api/queues/{id}", s.handleDeleteQueue)
	s.mux.HandleFunc("POST /api/queues/{id}/start", s.handleStartQueue)
	s.mux.HandleFunc("POST /api/queues/{id}/stop", s.handleStopQueue)

	s.mux.HandleFunc("GET /api/settings", s.handleGetSettings)
	s.mux.HandleFunc("PUT /api/settings", s.handleUpdateSettings)
	s.mux.HandleFunc("PUT /api/speed-limit", s.handleSpeedLimit)

	s.mux.HandleFunc("POST /api/ext/intercept", s.handleExtensionIntercept)
	s.mux.HandleFunc("POST /api/window/activate", s.handleActivateWindow)
	s.mux.HandleFunc("POST /api/window/hide", s.handleHideWindow)
	s.mux.HandleFunc("POST /api/app/shutdown", s.handleShutdown)

	if s.uiFS != nil {
		fileServer := http.FileServer(http.FS(s.uiFS))
		s.mux.Handle("/", fileServer)
	}
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]interface{}{
		"ok":    false,
		"error": msg,
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	snap := s.mgr.Snapshot()
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"ok":          true,
		"app":         "HyperIDM",
		"version":     engine.AppVersion,
		"activeCount": snap.ActiveCount,
		"queuedCount": snap.QueuedCount,
		"globalSpeed": snap.GlobalSpeed,
	})
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.mgr.Snapshot())
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch, unsub := s.mgr.Subscribe()
	defer unsub()

	// Send initial snapshot immediately
	if data, err := json.Marshal(s.mgr.Snapshot()); err == nil {
		_, _ = fmt.Fprintf(w, "event: snapshot\ndata: %s\n\n", data)
		flusher.Flush()
	}

	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepalive.C:
			_, _ = fmt.Fprintf(w, ": ping\n\n")
			flusher.Flush()
		case ev, open := <-ch:
			if !open {
				return
			}
			data, err := json.Marshal(ev.Data)
			if err != nil {
				continue
			}
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, data)
			flusher.Flush()
		}
	}
}

func (s *Server) handleProbe(w http.ResponseWriter, r *http.Request) {
	var req engine.ProbeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request JSON")
		return
	}
	res, err := s.mgr.Probe(r.Context(), req)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAddDownload(w http.ResponseWriter, r *http.Request) {
	var req engine.AddDownloadRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request JSON")
		return
	}
	task, err := s.mgr.AddDownload(r.Context(), req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, task)
}

type batchRequest struct {
	Pattern        string            `json:"pattern"`
	From           int               `json:"from"`
	To             int               `json:"to"`
	PadWidth       int               `json:"padWidth"`
	URLs           []string          `json:"urls"`
	PreviewOnly    bool              `json:"previewOnly"`
	QueueID        string            `json:"queueId"`
	Category       string            `json:"category"`
	SaveDir        string            `json:"saveDir"`
	MaxConnections int               `json:"maxConnections"`
	StartNow       *bool             `json:"startNow"`
	Headers        map[string]string `json:"headers"`
	Cookies        string            `json:"cookies"`
	Referer        string            `json:"referer"`
	UserAgent      string            `json:"userAgent"`
}

func (s *Server) handleBatchDownloads(w http.ResponseWriter, r *http.Request) {
	var req batchRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request JSON")
		return
	}

	var urls []string
	seen := make(map[string]bool)
	addUnique := func(u string) {
		u = strings.TrimSpace(u)
		if u == "" || seen[u] {
			return
		}
		seen[u] = true
		urls = append(urls, u)
	}

	if strings.TrimSpace(req.Pattern) != "" {
		expanded, err := engine.ExpandBatchPattern(req.Pattern, req.From, req.To, req.PadWidth)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		for _, u := range expanded {
			addUnique(u)
		}
	}
	for _, u := range req.URLs {
		addUnique(u)
	}

	if len(urls) == 0 {
		writeError(w, http.StatusBadRequest, "no valid URLs provided")
		return
	}

	if req.PreviewOnly {
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"urls":  urls,
			"count": len(urls),
		})
		return
	}

	var added []*engine.DownloadTask
	var failed []map[string]string
	for _, u := range urls {
		task, err := s.mgr.AddDownload(r.Context(), engine.AddDownloadRequest{
			URL:            u,
			QueueID:        req.QueueID,
			Category:       req.Category,
			SaveDir:        req.SaveDir,
			MaxConnections: req.MaxConnections,
			StartNow:       req.StartNow,
			Headers:        req.Headers,
			Cookies:        req.Cookies,
			Referer:        req.Referer,
			UserAgent:      req.UserAgent,
		})
		if err != nil {
			failed = append(failed, map[string]string{"url": u, "error": err.Error()})
			continue
		}
		added = append(added, task)
	}

	writeJSON(w, http.StatusCreated, map[string]interface{}{
		"added":  added,
		"failed": failed,
		"count":  len(added),
	})
}

type playlistDownloadItem struct {
	Index        int     `json:"index"`
	URL          string  `json:"url"`
	Title        string  `json:"title"`
	ThumbnailURL string  `json:"thumbnailUrl"`
	DurationSec  float64 `json:"durationSec"`
}

type playlistDownloadRequest struct {
	PlaylistTitle  string                 `json:"playlistTitle"`
	Items          []playlistDownloadItem `json:"items"`
	FormatID       string                 `json:"formatId"`
	Protocol       string                 `json:"protocol"`
	QueueID        string                 `json:"queueId"`
	Category       string                 `json:"category"`
	SaveDir        string                 `json:"saveDir"`
	CreateSubdir   bool                   `json:"createSubdir"`
	PrefixIndex    bool                   `json:"prefixIndex"`
	MaxConnections int                    `json:"maxConnections"`
	SpeedLimitBPS  int64                  `json:"speedLimitBps"`
	StartQueue     bool                   `json:"startQueue"`
	SubtitleLang   string                 `json:"subtitleLang"`
	EmbedSubtitles bool                   `json:"embedSubtitles"`
	AutoSubtitles  bool                   `json:"autoSubtitles"`
	Headers        map[string]string      `json:"headers"`
	Cookies        string                 `json:"cookies"`
	CookieEntries  []engine.BrowserCookie `json:"cookieEntries"`
	Referer        string                 `json:"referer"`
	UserAgent      string                 `json:"userAgent"`
}

func (s *Server) handlePlaylistDownloads(w http.ResponseWriter, r *http.Request) {
	var req playlistDownloadRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request JSON")
		return
	}
	if len(req.Items) == 0 {
		writeError(w, http.StatusBadRequest, "at least one playlist item is required")
		return
	}

	settings := s.mgr.Snapshot().Settings
	formatID := strings.TrimSpace(req.FormatID)
	if formatID == "" {
		formatID = "best"
	}
	protocol := strings.TrimSpace(req.Protocol)
	if protocol == "" {
		protocol = "ytdlp"
	}

	ext := ".mp4"
	defaultCat := "Video"
	if formatID == "audio-mp3" {
		ext = ".mp3"
		defaultCat = "Music"
	} else if formatID == "audio-m4a" {
		ext = ".m4a"
		defaultCat = "Music"
	}
	category := strings.TrimSpace(req.Category)
	if category == "" {
		category = defaultCat
	}

	baseSaveDir := strings.TrimSpace(req.SaveDir)
	if baseSaveDir == "" {
		if rule, ok := engine.FindCategoryByNameOrID(category, settings.Categories); ok {
			baseSaveDir = engine.ResolveSaveDir(settings.BaseDownloadDir, rule)
		} else {
			baseSaveDir = filepath.Join(settings.BaseDownloadDir, category)
		}
	}
	effectiveSaveDir := baseSaveDir
	if req.CreateSubdir && strings.TrimSpace(req.PlaylistTitle) != "" {
		subdirName := engine.SanitizeWindowsFilename(req.PlaylistTitle)
		if subdirName != "" {
			effectiveSaveDir = filepath.Join(baseSaveDir, subdirName)
		}
	}

	queueID := strings.TrimSpace(req.QueueID)
	if queueID == "" {
		queueID = "main"
	}

	maxIdx := len(req.Items)
	for _, it := range req.Items {
		if it.Index > maxIdx {
			maxIdx = it.Index
		}
	}
	padWidth := len(strconv.Itoa(maxIdx))
	if padWidth < 2 {
		padWidth = 2
	}

	falseVal := false
	var added []*engine.DownloadTask
	var failed []map[string]string

	for i, it := range req.Items {
		itemURL := strings.TrimSpace(it.URL)
		if itemURL == "" {
			failed = append(failed, map[string]string{"url": "", "error": "missing item URL"})
			continue
		}
		idx := it.Index
		if idx <= 0 {
			idx = i + 1
		}
		title := strings.TrimSpace(it.Title)
		if title == "" {
			title = fmt.Sprintf("Video %d", idx)
		}
		rawName := title + ext
		if req.PrefixIndex {
			rawName = fmt.Sprintf("%0*d - %s%s", padWidth, idx, title, ext)
		}
		fileName := engine.SanitizeWindowsFilename(rawName)

		task, err := s.mgr.AddDownload(r.Context(), engine.AddDownloadRequest{
			URL:            itemURL,
			FileName:       fileName,
			SaveDir:        effectiveSaveDir,
			Category:       category,
			QueueID:        queueID,
			Protocol:       protocol,
			FormatID:       formatID,
			SubtitleLang:   req.SubtitleLang,
			EmbedSubtitles: req.EmbedSubtitles,
			AutoSubtitles:  req.AutoSubtitles,
			VideoTitle:     title,
			ThumbnailURL:   strings.TrimSpace(it.ThumbnailURL),
			DurationSec:    it.DurationSec,
			MaxConnections: req.MaxConnections,
			SpeedLimitBPS:  req.SpeedLimitBPS,
			StartNow:       &falseVal,
			Headers:        req.Headers,
			Cookies:        req.Cookies,
			CookieEntries:  req.CookieEntries,
			Referer:        req.Referer,
			UserAgent:      req.UserAgent,
		})
		if err != nil {
			failed = append(failed, map[string]string{"url": itemURL, "error": err.Error()})
			continue
		}
		added = append(added, task)
	}

	if req.StartQueue && len(added) > 0 {
		_ = s.mgr.StartQueue(queueID)
	}

	writeJSON(w, http.StatusCreated, map[string]interface{}{
		"added":   added,
		"failed":  failed,
		"count":   len(added),
		"queueId": queueID,
		"saveDir": effectiveSaveDir,
	})
}

func (s *Server) handleGrabber(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL        string `json:"url"`
		ProbeSizes bool   `json:"probeSizes"`
		Cookies    string `json:"cookies"`
		Referer    string `json:"referer"`
		UserAgent  string `json:"userAgent"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request JSON")
		return
	}
	res, err := s.mgr.GrabSite(r.Context(), req.URL, engine.GrabOptions{
		ProbeSizes: req.ProbeSizes,
		Cookies:    req.Cookies,
		Referer:    req.Referer,
		UserAgent:  req.UserAgent,
	})
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGetDownload(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	task, ok := s.mgr.GetTask(id)
	if !ok {
		writeError(w, http.StatusNotFound, "download not found")
		return
	}
	writeJSON(w, http.StatusOK, task)
}

func (s *Server) handlePauseDownload(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.mgr.PauseTask(id); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	task, _ := s.mgr.GetTask(id)
	writeJSON(w, http.StatusOK, task)
}

func (s *Server) handleResumeDownload(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.mgr.ResumeTask(id); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	task, _ := s.mgr.GetTask(id)
	writeJSON(w, http.StatusOK, task)
}

func (s *Server) handleCancelDownload(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.mgr.CancelTask(id); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	task, _ := s.mgr.GetTask(id)
	writeJSON(w, http.StatusOK, task)
}

func (s *Server) handleRetryDownload(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.mgr.RetryTask(id); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	task, _ := s.mgr.GetTask(id)
	writeJSON(w, http.StatusOK, task)
}

func (s *Server) handleRefreshURL(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		URL        string            `json:"url"`
		Cookies    string            `json:"cookies"`
		Referer    string            `json:"referer"`
		Headers    map[string]string `json:"headers"`
		AutoResume *bool             `json:"autoResume"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request JSON")
		return
	}
	autoResume := true
	if req.AutoResume != nil {
		autoResume = *req.AutoResume
	}
	task, err := s.mgr.RefreshTaskURL(id, req.URL, req.Cookies, req.Referer, req.Headers, autoResume)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, task)
}

func (s *Server) handleChecksum(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		ExpectedChecksum string `json:"expectedChecksum"`
		Algo             string `json:"algo"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	task, err := s.mgr.VerifyTaskChecksum(id, req.ExpectedChecksum, req.Algo)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, task)
}

func (s *Server) handleOpenFile(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	task, ok := s.mgr.GetTask(id)
	if !ok {
		writeError(w, http.StatusNotFound, "download not found")
		return
	}
	if s.hooks.OpenFile == nil {
		writeError(w, http.StatusNotImplemented, "open file unavailable")
		return
	}
	if err := s.hooks.OpenFile(task.TargetPath); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleOpenFolder(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	task, ok := s.mgr.GetTask(id)
	if !ok {
		writeError(w, http.StatusNotFound, "download not found")
		return
	}
	if s.hooks.OpenFolder == nil {
		writeError(w, http.StatusNotImplemented, "open folder unavailable")
		return
	}
	target := task.TargetPath
	if task.Status != engine.StatusCompleted {
		target = task.SaveDir
	}
	if err := s.hooks.OpenFolder(target); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleDeleteDownload(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	deleteFile := r.URL.Query().Get("deleteFile") == "true"
	if err := s.mgr.DeleteTask(id, deleteFile); err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleBulkAction(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Action      string   `json:"action"`
		IDs         []string `json:"ids"`
		DeleteFiles bool     `json:"deleteFiles"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request JSON")
		return
	}
	if err := s.mgr.BulkAction(req.Action, req.IDs, req.DeleteFiles); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleGetQueues(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.mgr.Snapshot().Queues)
}

func (s *Server) handleUpsertQueue(w http.ResponseWriter, r *http.Request) {
	var q engine.QueueConfig
	if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request JSON")
		return
	}
	if pathID := r.PathValue("id"); pathID != "" {
		q.ID = pathID
	}
	saved, err := s.mgr.UpsertQueue(q)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleDeleteQueue(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.mgr.DeleteQueue(id); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleStartQueue(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.mgr.StartQueue(id); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleStopQueue(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.mgr.StopQueue(id); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.mgr.Snapshot().Settings)
}

func (s *Server) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var incoming engine.Settings
	if err := json.NewDecoder(r.Body).Decode(&incoming); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request JSON")
		return
	}
	saved := s.mgr.UpdateSettings(incoming)
	if s.hooks.OnSettingsChanged != nil {
		s.hooks.OnSettingsChanged(saved)
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleSpeedLimit(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled     bool   `json:"enabled"`
		BytesPerSec int64  `json:"bytesPerSec"`
		TaskID      string `json:"taskId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request JSON")
		return
	}
	if err := s.mgr.SetSpeedLimit(req.Enabled, req.BytesPerSec, req.TaskID); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.mgr.Snapshot().Settings)
}

func (s *Server) handleVideoProbe(w http.ResponseWriter, r *http.Request) {
	var req engine.VideoProbeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request JSON")
		return
	}
	res, err := s.mgr.ProbeVideoStream(r.Context(), req)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleToolchainStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.mgr.GetToolchainStatus())
}

func (s *Server) handleToolchainInstall(w http.ResponseWriter, r *http.Request) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		_, _ = s.mgr.UpdateToolchain(ctx)
	}()
	writeJSON(w, http.StatusAccepted, map[string]interface{}{
		"ok":     true,
		"status": s.mgr.GetToolchainStatus(),
	})
}

func (s *Server) handleGetUpdates(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.mgr.GetCachedUpdateStatus())
}

func (s *Server) handleCheckUpdates(w http.ResponseWriter, r *http.Request) {
	res, err := s.mgr.CheckForUpdate(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDownloadUpdate(w http.ResponseWriter, r *http.Request) {
	task, err := s.mgr.DownloadLatestUpdate(r.Context())
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, task)
}

func (s *Server) handleExtensionIntercept(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL           string                 `json:"url"`
		FileName      string                 `json:"fileName"`
		FileSize      int64                  `json:"fileSize"`
		Title         string                 `json:"title"`
		PageURL       string                 `json:"pageUrl"`
		Cookies       string                 `json:"cookies"`
		CookieEntries []engine.BrowserCookie `json:"cookieEntries"`
		Referer       string                 `json:"referer"`
		UserAgent     string                 `json:"userAgent"`
		Headers       map[string]string      `json:"headers"`
		ForceStart    bool                   `json:"forceStart"`
		Mode          string                 `json:"mode"` // "download" | "video" | "grabber"
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request JSON")
		return
	}
	if strings.TrimSpace(req.URL) == "" {
		writeError(w, http.StatusBadRequest, "url is required")
		return
	}

	settings := s.mgr.Snapshot().Settings
	if req.Mode == "grabber" {
		if s.hooks.ActivateWindow != nil {
			s.hooks.ActivateWindow("")
		}
		s.mgr.BroadcastEvent(engine.Event{
			Type: "open_grabber_modal",
			Data: map[string]string{
				"url":     req.URL,
				"cookies": req.Cookies,
				"referer": req.Referer,
			},
		})
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"accepted": true,
			"action":   "grabber",
		})
		return
	}

	proto := engine.ClassifyURLProtocol(req.URL, "")
	if req.Mode == "video" || proto != "http" {
		if s.hooks.ActivateWindow != nil {
			s.hooks.ActivateWindow("")
		}
		s.mgr.BroadcastEvent(engine.Event{
			Type: "open_add_modal",
			Data: map[string]interface{}{
				"url":           req.URL,
				"fileName":      req.FileName,
				"title":         req.Title,
				"pageUrl":       req.PageURL,
				"cookies":       req.Cookies,
				"cookieEntries": req.CookieEntries,
				"referer":       req.Referer,
				"userAgent":     req.UserAgent,
				"headers":       req.Headers,
				"isVideoStream": true,
				"protocol":      proto,
			},
		})
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"accepted": true,
			"action":   "video_dialog",
		})
		return
	}

	if !req.ForceStart {
		if !settings.AutoCaptureExt {
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"accepted": false,
				"reason":   "auto-capture disabled",
			})
			return
		}
		if settings.MinInterceptSizeKB > 0 && req.FileSize > 0 && req.FileSize < settings.MinInterceptSizeKB*1024 {
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"accepted": false,
				"reason":   "below minimum size threshold",
			})
			return
		}
		if settings.AutoShowDialogOnIntercept {
			if s.hooks.ActivateWindow != nil {
				s.hooks.ActivateWindow("")
			}
			s.mgr.BroadcastEvent(engine.Event{
				Type: "open_add_modal",
				Data: map[string]interface{}{
					"url":           req.URL,
					"fileName":      req.FileName,
					"cookies":       req.Cookies,
					"cookieEntries": req.CookieEntries,
					"referer":       req.Referer,
					"userAgent":     req.UserAgent,
					"headers":       req.Headers,
				},
			})
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"accepted": true,
				"action":   "dialog",
			})
			return
		}
	}

	task, err := s.mgr.AddDownload(r.Context(), engine.AddDownloadRequest{
		URL:           req.URL,
		FileName:      req.FileName,
		Cookies:       req.Cookies,
		CookieEntries: req.CookieEntries,
		Referer:       req.Referer,
		UserAgent:     req.UserAgent,
		Headers:       req.Headers,
	})
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"accepted": false,
			"error":    err.Error(),
		})
		return
	}

	if s.hooks.ActivateWindow != nil && req.ForceStart {
		s.hooks.ActivateWindow("")
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"accepted": true,
		"action":   "started",
		"task":     task,
	})
}

func (s *Server) handleActivateWindow(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL string `json:"url"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	if s.hooks.ActivateWindow != nil {
		s.hooks.ActivateWindow(req.URL)
	}
	if strings.TrimSpace(req.URL) != "" {
		s.mgr.BroadcastEvent(engine.Event{
			Type: "open_add_modal",
			Data: map[string]string{
				"url": req.URL,
			},
		})
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleHideWindow(w http.ResponseWriter, r *http.Request) {
	if s.hooks.HideWindow != nil {
		s.hooks.HideWindow()
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleShutdown(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	if s.hooks.RequestShutdown != nil {
		go func() {
			time.Sleep(100 * time.Millisecond)
			s.hooks.RequestShutdown()
		}()
	}
}
