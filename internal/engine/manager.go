package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Manager orchestrates all download tasks, queues, speed limits, persistence, and event streams.
type Manager struct {
	mu            sync.RWMutex
	configDir     string
	statePath     string
	settings      Settings
	tasks         map[string]*DownloadTask
	taskOrder     []string
	queues        map[string]*QueueConfig
	queueOrder    []string
	globalLimiter *TokenBucketLimiter
	httpClient    *http.Client

	speedHistory []SpeedSample
	lastSpeedSum int64

	rootCtx    context.Context
	rootCancel context.CancelFunc
	wg         sync.WaitGroup

	subMu       sync.RWMutex
	subscribers map[chan Event]struct{}

	saveMu        sync.Mutex
	lastSavedAt   time.Time
	saveScheduled bool

	toolchainMu         sync.Mutex
	toolchainStateMu    sync.Mutex
	toolchainInstalling bool
	toolchainMessage    string
	cachedYtDlpPath     string
	cachedYtDlpVer      string

	updateMu     sync.RWMutex
	lastUpdate   *UpdateCheckResult
	updateAPIURL string
}

// NewManager initializes the download engine, restoring state.json if present.
func NewManager(configDir string) (*Manager, error) {
	if configDir == "" {
		if uc, err := os.UserConfigDir(); err == nil && uc != "" {
			configDir = filepath.Join(uc, "HyperIDM")
		} else {
			configDir = filepath.Join(".", ".hyperidm")
		}
	}
	if err := os.MkdirAll(configDir, 0755); err != nil {
		return nil, err
	}

	rootCtx, rootCancel := context.WithCancel(context.Background())
	m := &Manager{
		configDir:     configDir,
		statePath:     filepath.Join(configDir, "state.json"),
		settings:      DefaultSettings(configDir),
		tasks:         make(map[string]*DownloadTask),
		queues:        make(map[string]*QueueConfig),
		subscribers:   make(map[chan Event]struct{}),
		rootCtx:       rootCtx,
		rootCancel:    rootCancel,
		speedHistory:  make([]SpeedSample, 0, 60),
		globalLimiter: NewLimiter(0),
	}

	for _, q := range DefaultQueues() {
		m.queues[q.ID] = q
		m.queueOrder = append(m.queueOrder, q.ID)
	}

	if st, err := loadState(m.statePath); err == nil && st != nil {
		if st.Settings.BaseDownloadDir != "" {
			m.settings = st.Settings
		}
		if st.Version < 2 {
			m.settings.CloseToTray = true
		}
		if st.Version < 3 {
			m.settings.AutoCheckUpdates = true
		}
		if len(m.settings.Categories) == 0 {
			m.settings.Categories = DefaultCategories()
		}
		if len(m.settings.MonitoredExtensions) == 0 {
			m.settings.MonitoredExtensions = DefaultMonitoredExtensions()
		}
		if m.settings.DefaultConnections <= 0 {
			m.settings.DefaultConnections = 8
		}
		if m.settings.Port <= 0 {
			m.settings.Port = 16888
		}
		if m.settings.Theme == "" {
			m.settings.Theme = "dark"
		}

		if len(st.Queues) > 0 {
			m.queues = make(map[string]*QueueConfig, len(st.Queues))
			m.queueOrder = nil
			for _, q := range st.Queues {
				q.Running = false
				m.queues[q.ID] = q
				m.queueOrder = append(m.queueOrder, q.ID)
			}
			if _, ok := m.queues["main"]; !ok {
				dq := DefaultQueues()[0]
				m.queues[dq.ID] = dq
				m.queueOrder = append([]string{dq.ID}, m.queueOrder...)
			}
		}

		var autoResumeIDs []string
		for _, t := range st.Tasks {
			if t == nil || t.ID == "" {
				continue
			}
			wasActive := t.Status == StatusDownloading || t.Status == StatusProbing || t.Status == StatusVerifying || t.Status == StatusMerging
			if wasActive {
				t.Status = StatusPaused
				if m.settings.AutoResumeOnStartup {
					autoResumeIDs = append(autoResumeIDs, t.ID)
				}
			}
			for _, seg := range t.Segments {
				if seg.State == "downloading" || seg.State == "connecting" {
					seg.State = "paused"
				}
				seg.SpeedBPS = 0
			}
			t.ActiveConnections = 0
			t.SpeedBPS = 0
			t.ETASeconds = -1
			t.limiter = NewLimiter(t.SpeedLimitBPS)
			m.tasks[t.ID] = t
			m.taskOrder = append(m.taskOrder, t.ID)
		}

		m.applyGlobalLimiterLocked()
		m.httpClient = buildHTTPClient(m.settings.ProxyURL)

		m.startBackgroundLoops()
		for _, id := range autoResumeIDs {
			_ = m.ResumeTask(id)
		}
		return m, nil
	}

	m.applyGlobalLimiterLocked()
	m.httpClient = buildHTTPClient(m.settings.ProxyURL)
	m.startBackgroundLoops()
	return m, nil
}

func (m *Manager) applyGlobalLimiterLocked() {
	if m.settings.SpeedLimitEnabled && m.settings.GlobalSpeedLimitBPS > 0 {
		m.globalLimiter.SetRate(m.settings.GlobalSpeedLimitBPS)
	} else {
		m.globalLimiter.SetRate(0)
	}
}

func (m *Manager) getHTTPClient() *http.Client {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.httpClient
}

func (m *Manager) getSettingsSnapshot() Settings {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.settings
}

func (m *Manager) getDefaultUserAgent() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.settings.DefaultUserAgent != "" {
		return m.settings.DefaultUserAgent
	}
	return defaultUserAgent
}

func (m *Manager) startBackgroundLoops() {
	m.wg.Add(3)
	go m.speedTickerLoop()
	go m.uiBroadcastLoop()
	go m.schedulerLoop()
}

func (m *Manager) speedTickerLoop() {
	defer m.wg.Done()
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-m.rootCtx.Done():
			return
		case now := <-ticker.C:
			m.sampleSpeeds(now)
		}
	}
}

func (m *Manager) sampleSpeeds(now time.Time) {
	m.mu.Lock()
	var globalSpeed int64
	activeCount := 0
	for _, id := range m.taskOrder {
		t := m.tasks[id]
		if t == nil {
			continue
		}
		t.mu.Lock()
		if t.Status == StatusDownloading {
			activeCount++
			dt := now.Sub(t.lastTick).Seconds()
			if dt <= 0 {
				dt = 1.0
			}
			delta := t.Downloaded - t.lastBytes
			if delta < 0 {
				delta = 0
			}
			inst := float64(delta) / dt
			if t.emaSpeed == 0 {
				t.emaSpeed = inst
			} else {
				t.emaSpeed = 0.6*inst + 0.4*t.emaSpeed
			}
			t.SpeedBPS = int64(t.emaSpeed)
			t.lastBytes = t.Downloaded
			t.lastTick = now

			if t.TotalSize > 0 && t.SpeedBPS > 0 {
				rem := t.TotalSize - t.Downloaded
				if rem < 0 {
					rem = 0
				}
				t.ETASeconds = rem / t.SpeedBPS
			} else {
				t.ETASeconds = -1
			}

			// Per-segment speeds
			for _, seg := range t.Segments {
				if seg.State == "downloading" {
					sdt := now.Sub(seg.lastTime).Seconds()
					if sdt <= 0 {
						sdt = dt
					}
					sDelta := seg.Current - seg.lastBytes
					if sDelta < 0 {
						sDelta = 0
					}
					seg.SpeedBPS = int64(float64(sDelta) / sdt)
					seg.lastBytes = seg.Current
					seg.lastTime = now
				} else {
					seg.SpeedBPS = 0
				}
			}

			globalSpeed += t.SpeedBPS
		} else {
			t.SpeedBPS = 0
			t.emaSpeed = 0
		}
		t.mu.Unlock()
	}

	m.lastSpeedSum = globalSpeed
	m.speedHistory = append(m.speedHistory, SpeedSample{
		Timestamp: now.UnixMilli(),
		SpeedBPS:  globalSpeed,
	})
	if len(m.speedHistory) > 60 {
		m.speedHistory = m.speedHistory[len(m.speedHistory)-60:]
	}
	m.mu.Unlock()

	if activeCount > 0 {
		m.scheduleThrottledSave()
	}

	m.BroadcastEvent(Event{
		Type: "speed_tick",
		Data: map[string]interface{}{
			"ts":             now.UnixMilli(),
			"globalSpeedBps": globalSpeed,
			"activeCount":    activeCount,
		},
	})
}

func (m *Manager) uiBroadcastLoop() {
	defer m.wg.Done()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-m.rootCtx.Done():
			return
		case <-ticker.C:
			snap := m.Snapshot()
			if snap.ActiveCount > 0 {
				m.BroadcastEvent(Event{
					Type: "snapshot",
					Data: snap,
				})
			}
		}
	}
}

func (m *Manager) schedulerLoop() {
	defer m.wg.Done()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-m.rootCtx.Done():
			return
		case now := <-ticker.C:
			m.evaluateQueueSchedules(now)
		}
	}
}

func (m *Manager) evaluateQueueSchedules(now time.Time) {
	m.mu.Lock()
	var toStart []string
	var toStop []string
	for _, id := range m.queueOrder {
		q := m.queues[id]
		if q == nil || !q.ScheduleEnabled {
			continue
		}
		inWin := isWithinScheduleWindow(q, now)
		if inWin && !q.Running {
			toStart = append(toStart, q.ID)
		} else if !inWin && q.Running && q.AutoStopAtEnd {
			toStop = append(toStop, q.ID)
		}
	}
	m.mu.Unlock()

	for _, id := range toStart {
		_ = m.StartQueue(id)
	}
	for _, id := range toStop {
		_ = m.StopQueue(id)
	}
}

// Subscribe creates a buffered SSE listener channel and returns an unsubscribe closure.
func (m *Manager) Subscribe() (chan Event, func()) {
	ch := make(chan Event, 32)
	m.subMu.Lock()
	m.subscribers[ch] = struct{}{}
	m.subMu.Unlock()

	unsub := func() {
		m.subMu.Lock()
		if _, ok := m.subscribers[ch]; ok {
			delete(m.subscribers, ch)
			close(ch)
		}
		m.subMu.Unlock()
	}
	return ch, unsub
}

// BroadcastEvent emits an event to all connected UI/SSE clients without blocking slow consumers.
func (m *Manager) BroadcastEvent(ev Event) {
	m.subMu.RLock()
	defer m.subMu.RUnlock()
	for ch := range m.subscribers {
		select {
		case ch <- ev:
		default:
		}
	}
}

func (m *Manager) broadcastTask(task *DownloadTask) {
	if task == nil {
		return
	}
	m.BroadcastEvent(Event{
		Type: "task_update",
		Data: task.Clone(),
	})
}

func (m *Manager) scheduleThrottledSave() {
	m.saveMu.Lock()
	if time.Since(m.lastSavedAt) < time.Second {
		m.saveMu.Unlock()
		return
	}
	m.lastSavedAt = time.Now()
	m.saveMu.Unlock()
	m.saveStateImmediate()
}

func (m *Manager) saveStateImmediate() {
	m.mu.RLock()
	tasks := make([]*DownloadTask, 0, len(m.taskOrder))
	for _, id := range m.taskOrder {
		if t := m.tasks[id]; t != nil {
			tasks = append(tasks, t.Clone())
		}
	}
	queues := make([]*QueueConfig, 0, len(m.queueOrder))
	for _, id := range m.queueOrder {
		if q := m.queues[id]; q != nil {
			qc := *q
			queues = append(queues, &qc)
		}
	}
	st := &PersistedState{
		Version:  3,
		Tasks:    tasks,
		Queues:   queues,
		Settings: m.settings,
	}
	m.mu.RUnlock()

	m.saveMu.Lock()
	m.lastSavedAt = time.Now()
	_ = saveStateAtomic(m.statePath, st)
	m.saveMu.Unlock()
}

// Snapshot returns a full thread-safe snapshot of engine state for REST/SSE consumers.
func (m *Manager) Snapshot() StateSnapshot {
	m.mu.RLock()
	defer m.mu.RUnlock()

	tasks := make([]*DownloadTask, 0, len(m.taskOrder))
	activeCount := 0
	queuedCount := 0
	for i := len(m.taskOrder) - 1; i >= 0; i-- {
		t := m.tasks[m.taskOrder[i]]
		if t == nil {
			continue
		}
		cp := t.Clone()
		if cp.Status == StatusDownloading || cp.Status == StatusProbing || cp.Status == StatusVerifying || cp.Status == StatusMerging {
			activeCount++
		} else if cp.Status == StatusQueued {
			queuedCount++
		}
		tasks = append(tasks, cp)
	}

	queues := make([]*QueueConfig, 0, len(m.queueOrder))
	for _, id := range m.queueOrder {
		if q := m.queues[id]; q != nil {
			qc := *q
			queues = append(queues, &qc)
		}
	}

	hist := make([]SpeedSample, len(m.speedHistory))
	copy(hist, m.speedHistory)

	cats := make([]CategoryRule, len(m.settings.Categories))
	copy(cats, m.settings.Categories)

	return StateSnapshot{
		Tasks:        tasks,
		Queues:       queues,
		Categories:   cats,
		Settings:     m.settings,
		SpeedHistory: hist,
		GlobalSpeed:  m.lastSpeedSum,
		ActiveCount:  activeCount,
		QueuedCount:  queuedCount,
	}
}

// Probe executes a URL probe using the configured HTTP/proxy client.
func (m *Manager) Probe(ctx context.Context, req ProbeRequest) (*ProbeResult, error) {
	settings := m.getSettingsSnapshot()
	if proto := ClassifyURLProtocol(req.URL, ""); proto != "http" {
		fn := SanitizeWindowsFilename(extractFilename("", req.URL, ""))
		if proto == "hls" || proto == "dash" || proto == "ytdlp" {
			stem := strings.TrimSuffix(fn, filepath.Ext(fn))
			if stem == "" || stem == "download" {
				stem = "video"
			}
			fn = SanitizeWindowsFilename(stem + ".mp4")
		}
		cat := DetectCategory(fn, settings.Categories)
		return &ProbeResult{
			URL:          strings.TrimSpace(req.URL),
			FinalURL:     strings.TrimSpace(req.URL),
			FileName:     fn,
			TotalSize:    -1,
			AcceptRanges: true,
			Category:     cat.Name,
			SaveDir:      ResolveSaveDir(settings.BaseDownloadDir, cat),
			StatusCode:   200,
			IsStream:     true,
			Protocol:     proto,
		}, nil
	}
	return ProbeURL(ctx, req, m.getHTTPClient(), settings)
}

// AddDownload probes (if needed), persists, and either starts or queues a download task.
func (m *Manager) AddDownload(ctx context.Context, req AddDownloadRequest) (*DownloadTask, error) {
	settings := m.getSettingsSnapshot()

	protocol := strings.TrimSpace(strings.ToLower(req.Protocol))
	if protocol == "" {
		protocol = ClassifyURLProtocol(req.URL, req.KnownContentType)
	}

	var probeRes *ProbeResult
	if protocol == "hls" || protocol == "dash" || protocol == "ytdlp" {
		fn := strings.TrimSpace(req.FileName)
		if fn == "" && strings.TrimSpace(req.VideoTitle) != "" {
			ext := ".mp4"
			if req.FormatID == "audio-mp3" {
				ext = ".mp3"
			} else if req.FormatID == "audio-m4a" || strings.HasPrefix(req.FormatID, "dash-audio:") {
				ext = ".m4a"
			}
			fn = SanitizeWindowsFilename(req.VideoTitle + ext)
		}
		if fn == "" {
			ext := ".mp4"
			if req.FormatID == "audio-mp3" {
				ext = ".mp3"
			} else if req.FormatID == "audio-m4a" || strings.HasPrefix(req.FormatID, "dash-audio:") {
				ext = ".m4a"
			}
			base := extractFilename("", req.URL, "")
			stem := strings.TrimSuffix(base, filepath.Ext(base))
			if stem == "" || stem == "download" || stem == "watch" || stem == "index" || stem == "master" {
				stem = "video"
			}
			fn = SanitizeWindowsFilename(stem + ext)
		}
		tot := int64(-1)
		if req.KnownTotalSize != nil {
			tot = *req.KnownTotalSize
		}
		probeRes = &ProbeResult{
			URL:          req.URL,
			FinalURL:     req.URL,
			FileName:     SanitizeWindowsFilename(fn),
			TotalSize:    tot,
			AcceptRanges: true,
			ContentType:  req.KnownContentType,
			IsStream:     true,
			Protocol:     protocol,
		}
	} else if req.KnownTotalSize != nil && req.KnownAcceptRanges != nil && req.FileName != "" {
		probeRes = &ProbeResult{
			URL:          req.URL,
			FinalURL:     req.KnownFinalURL,
			FileName:     SanitizeWindowsFilename(req.FileName),
			TotalSize:    *req.KnownTotalSize,
			AcceptRanges: *req.KnownAcceptRanges,
			ContentType:  req.KnownContentType,
			Protocol:     protocol,
		}
		if probeRes.FinalURL == "" {
			probeRes.FinalURL = req.URL
		}
	} else {
		pCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		res, err := ProbeURL(pCtx, ProbeRequest{
			URL:       req.URL,
			Headers:   req.Headers,
			Cookies:   req.Cookies,
			Referer:   req.Referer,
			UserAgent: req.UserAgent,
			Username:  req.Username,
			Password:  req.Password,
		}, m.getHTTPClient(), settings)
		cancel()
		if err != nil {
			return nil, err
		}
		probeRes = res
		if res.Protocol != "" {
			protocol = res.Protocol
		}
	}

	fileName := probeRes.FileName
	if strings.TrimSpace(req.FileName) != "" {
		fileName = SanitizeWindowsFilename(req.FileName)
	}

	catRule := DetectCategory(fileName, settings.Categories)
	if strings.TrimSpace(req.Category) != "" {
		if matched, ok := FindCategoryByNameOrID(req.Category, settings.Categories); ok {
			catRule = matched
		}
	}

	saveDir := strings.TrimSpace(req.SaveDir)
	if saveDir == "" {
		saveDir = ResolveSaveDir(settings.BaseDownloadDir, catRule)
	}
	if err := os.MkdirAll(saveDir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create save folder: %w", err)
	}

	finalName, targetPath := DeduplicatePath(saveDir, fileName)

	maxConns := req.MaxConnections
	if maxConns <= 0 {
		maxConns = settings.DefaultConnections
	}
	if maxConns < 1 {
		maxConns = 1
	}
	if maxConns > 32 {
		maxConns = 32
	}

	queueID := strings.TrimSpace(req.QueueID)
	if queueID == "" {
		queueID = "main"
	}

	startNow := true
	if req.StartNow != nil {
		startNow = *req.StartNow
	}

	status := StatusQueued
	if startNow {
		status = StatusDownloading
	}

	task := &DownloadTask{
		ID:               newTaskID(),
		URL:              req.URL,
		FinalURL:         probeRes.FinalURL,
		FileName:         finalName,
		SaveDir:          saveDir,
		TargetPath:       targetPath,
		Category:         catRule.Name,
		QueueID:          queueID,
		Status:           status,
		Protocol:         protocol,
		FormatID:         strings.TrimSpace(req.FormatID),
		SubtitleLang:     sanitizeSubtitleLang(req.SubtitleLang),
		EmbedSubtitles:   req.EmbedSubtitles,
		AutoSubtitles:    req.AutoSubtitles,
		VideoTitle:       strings.TrimSpace(req.VideoTitle),
		ThumbnailURL:     strings.TrimSpace(req.ThumbnailURL),
		DurationSec:      req.DurationSec,
		TotalSize:        probeRes.TotalSize,
		Downloaded:       0,
		ETASeconds:       -1,
		AcceptRanges:     probeRes.AcceptRanges,
		MaxConnections:   maxConns,
		SpeedLimitBPS:    req.SpeedLimitBPS,
		Headers:          req.Headers,
		Cookies:          req.Cookies,
		CookieEntries:    req.CookieEntries,
		Referer:          req.Referer,
		UserAgent:        req.UserAgent,
		Username:         req.Username,
		Password:         req.Password,
		ExpectedChecksum: strings.TrimSpace(req.ExpectedChecksum),
		ChecksumAlgo:     strings.TrimSpace(req.ChecksumAlgo),
		ContentType:      probeRes.ContentType,
		Segments:         []*Segment{},
		Logs:             []LogEntry{},
		CreatedAt:        time.Now(),
		limiter:          NewLimiter(req.SpeedLimitBPS),
	}
	task.AddLog("info", fmt.Sprintf("Added %s download %s (%d bytes, range=%v, threads=%d)", protocol, finalName, probeRes.TotalSize, probeRes.AcceptRanges, maxConns))

	m.mu.Lock()
	if _, ok := m.queues[queueID]; !ok {
		task.QueueID = "main"
	}
	m.tasks[task.ID] = task
	m.taskOrder = append(m.taskOrder, task.ID)
	m.mu.Unlock()

	if startNow {
		if err := m.startTaskInternal(task); err != nil {
			return nil, err
		}
	} else {
		m.saveStateImmediate()
		m.broadcastTask(task)
		m.scheduleNextQueued()
	}

	return task.Clone(), nil
}

func (m *Manager) startTaskInternal(task *DownloadTask) error {
	task.mu.Lock()
	if task.running {
		task.mu.Unlock()
		return nil
	}
	dlCtx, cancel := context.WithCancel(m.rootCtx)
	task.cancel = cancel
	task.running = true
	task.Status = StatusDownloading
	task.Error = ""
	task.mu.Unlock()

	m.saveStateImmediate()
	m.broadcastTask(task)

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.runDownloadTask(dlCtx, task)
	}()
	return nil
}

// GetTask returns a safe clone of a task by ID.
func (m *Manager) GetTask(id string) (*DownloadTask, bool) {
	m.mu.RLock()
	t := m.tasks[id]
	m.mu.RUnlock()
	if t == nil {
		return nil, false
	}
	return t.Clone(), true
}

// PauseTask pauses an active or queued download while preserving all segment cursors and .part bytes.
func (m *Manager) PauseTask(id string) error {
	m.mu.RLock()
	t := m.tasks[id]
	m.mu.RUnlock()
	if t == nil {
		return errors.New("download task not found")
	}

	t.mu.Lock()
	if t.Status == StatusCompleted {
		t.mu.Unlock()
		return errors.New("cannot pause completed download")
	}
	t.Status = StatusPaused
	cancel := t.cancel
	t.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	m.waitTaskStopped(t, 4*time.Second)
	m.saveStateImmediate()
	m.broadcastTask(t)
	return nil
}

// ResumeTask starts or resumes a paused, queued, errored, or canceled download.
func (m *Manager) ResumeTask(id string) error {
	m.mu.RLock()
	t := m.tasks[id]
	m.mu.RUnlock()
	if t == nil {
		return errors.New("download task not found")
	}

	t.mu.Lock()
	if t.Status == StatusCompleted {
		t.mu.Unlock()
		return errors.New("download already completed")
	}
	if t.running {
		t.mu.Unlock()
		return nil
	}
	t.mu.Unlock()

	return m.startTaskInternal(t)
}

// CancelTask stops an active download and sets its status to canceled.
func (m *Manager) CancelTask(id string) error {
	m.mu.RLock()
	t := m.tasks[id]
	m.mu.RUnlock()
	if t == nil {
		return errors.New("download task not found")
	}

	t.mu.Lock()
	if t.Status == StatusCompleted {
		t.mu.Unlock()
		return errors.New("cannot cancel completed download")
	}
	t.Status = StatusCanceled
	cancel := t.cancel
	t.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	m.waitTaskStopped(t, 4*time.Second)
	m.saveStateImmediate()
	m.broadcastTask(t)
	return nil
}

// RetryTask resets error state and resumes (or restarts single-stream) a task.
func (m *Manager) RetryTask(id string) error {
	m.mu.RLock()
	t := m.tasks[id]
	m.mu.RUnlock()
	if t == nil {
		return errors.New("download task not found")
	}

	t.mu.Lock()
	if t.running {
		t.mu.Unlock()
		return nil
	}
	t.Error = ""
	t.RetryCount++
	if !t.AcceptRanges || t.TotalSize <= 0 {
		t.Segments = nil
		t.Downloaded = 0
	}
	t.mu.Unlock()

	return m.startTaskInternal(t)
}

// RefreshTaskURL updates an expired signed URL, cookies, referer, or headers on a paused/errored task without losing downloaded bytes.
func (m *Manager) RefreshTaskURL(id, newURL, cookies, referer string, headers map[string]string, autoResume bool) (*DownloadTask, error) {
	m.mu.RLock()
	t := m.tasks[id]
	m.mu.RUnlock()
	if t == nil {
		return nil, errors.New("download task not found")
	}

	t.mu.Lock()
	if t.running {
		t.mu.Unlock()
		return nil, errors.New("pause the download before refreshing its address")
	}
	if t.Status == StatusCompleted {
		t.mu.Unlock()
		return nil, errors.New("cannot refresh URL of completed download")
	}
	origSize := t.TotalSize
	ua := t.UserAgent
	user := t.Username
	pass := t.Password
	mergedHeaders := make(map[string]string, len(t.Headers)+len(headers))
	for k, v := range t.Headers {
		mergedHeaders[k] = v
	}
	for k, v := range headers {
		mergedHeaders[k] = v
	}
	effectiveCookies := t.Cookies
	if strings.TrimSpace(cookies) != "" {
		effectiveCookies = cookies
	}
	effectiveReferer := t.Referer
	if strings.TrimSpace(referer) != "" {
		effectiveReferer = referer
	}
	t.mu.Unlock()

	probeCtx, cancel := context.WithTimeout(m.rootCtx, 15*time.Second)
	res, err := ProbeURL(probeCtx, ProbeRequest{
		URL:       newURL,
		Headers:   mergedHeaders,
		Cookies:   effectiveCookies,
		Referer:   effectiveReferer,
		UserAgent: ua,
		Username:  user,
		Password:  pass,
	}, m.getHTTPClient(), m.getSettingsSnapshot())
	cancel()
	if err != nil {
		return nil, fmt.Errorf("new URL probe failed: %w", err)
	}
	if origSize > 0 && res.TotalSize > 0 && res.TotalSize != origSize {
		return nil, fmt.Errorf("new URL size (%d bytes) does not match existing partial download (%d bytes)", res.TotalSize, origSize)
	}

	t.mu.Lock()
	t.URL = res.URL
	t.FinalURL = res.FinalURL
	t.Cookies = effectiveCookies
	t.Referer = effectiveReferer
	t.Headers = mergedHeaders
	t.Error = ""
	if res.AcceptRanges {
		t.AcceptRanges = true
	}
	t.addLogLocked("success", fmt.Sprintf("Refreshed download URL -> %s (preserving %d downloaded bytes)", res.URL, t.Downloaded))
	t.mu.Unlock()

	m.saveStateImmediate()
	m.broadcastTask(t)

	if autoResume {
		if err := m.ResumeTask(id); err != nil {
			return nil, err
		}
	}
	return t.Clone(), nil
}

// VerifyTaskChecksum computes SHA-256 and MD5 on the task's downloaded file (or .part file) and checks against ExpectedChecksum.
func (m *Manager) VerifyTaskChecksum(id, expectedChecksum, algo string) (*DownloadTask, error) {
	m.mu.RLock()
	t := m.tasks[id]
	m.mu.RUnlock()
	if t == nil {
		return nil, errors.New("download task not found")
	}

	t.mu.Lock()
	if t.running {
		t.mu.Unlock()
		return nil, errors.New("wait until download finishes or pauses before verifying checksum")
	}
	target := t.TargetPath
	if t.Status != StatusCompleted {
		target = t.TargetPath + ".part"
	}
	if strings.TrimSpace(expectedChecksum) != "" {
		t.ExpectedChecksum = strings.TrimSpace(expectedChecksum)
	}
	if strings.TrimSpace(algo) != "" {
		t.ChecksumAlgo = strings.TrimSpace(strings.ToLower(algo))
	}
	exp := strings.ToLower(strings.TrimSpace(t.ExpectedChecksum))
	chosenAlgo := strings.ToLower(strings.TrimSpace(t.ChecksumAlgo))
	t.mu.Unlock()

	shaHex, md5Hex, err := computeFileChecksums(target)
	if err != nil {
		return nil, err
	}

	t.mu.Lock()
	t.ComputedSHA256 = shaHex
	t.ComputedMD5 = md5Hex
	if exp != "" {
		if chosenAlgo == "" {
			if len(exp) == 32 {
				chosenAlgo = "md5"
			} else {
				chosenAlgo = "sha256"
			}
		}
		actual := shaHex
		if chosenAlgo == "md5" {
			actual = md5Hex
		}
		ok := strings.EqualFold(actual, exp)
		t.ChecksumVerified = &ok
		if ok {
			t.addLogLocked("success", fmt.Sprintf("%s verified: %s", strings.ToUpper(chosenAlgo), actual))
		} else {
			t.addLogLocked("error", fmt.Sprintf("%s mismatch: expected %s, got %s", strings.ToUpper(chosenAlgo), exp, actual))
		}
	} else {
		t.addLogLocked("info", fmt.Sprintf("Computed SHA-256: %s | MD5: %s", shaHex, md5Hex))
	}
	t.mu.Unlock()

	m.saveStateImmediate()
	m.broadcastTask(t)
	return t.Clone(), nil
}

// DeleteTask stops the task if active, removes .part file, optionally removes final file, and deletes from state.
func (m *Manager) DeleteTask(id string, deleteFile bool) error {
	m.mu.RLock()
	t := m.tasks[id]
	m.mu.RUnlock()
	if t == nil {
		return errors.New("download task not found")
	}

	t.mu.Lock()
	t.Status = StatusCanceled
	cancel := t.cancel
	targetPath := t.TargetPath
	t.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	m.waitTaskStopped(t, 4*time.Second)

	if targetPath != "" {
		_ = os.Remove(targetPath + ".part")
		_ = os.RemoveAll(targetPath + ".hls")
		_ = os.RemoveAll(targetPath + ".dash")
		if deleteFile {
			_ = os.Remove(targetPath)
		}
	}

	m.mu.Lock()
	delete(m.tasks, id)
	for i, tid := range m.taskOrder {
		if tid == id {
			m.taskOrder = append(m.taskOrder[:i], m.taskOrder[i+1:]...)
			break
		}
	}
	m.mu.Unlock()

	m.saveStateImmediate()
	m.BroadcastEvent(Event{Type: "snapshot", Data: m.Snapshot()})
	return nil
}

// BulkAction applies mass operations like resume_all, pause_all, clear_completed, delete_selected.
func (m *Manager) BulkAction(action string, ids []string, deleteFiles bool) error {
	switch action {
	case "pause_all":
		m.mu.RLock()
		var activeIDs []string
		for _, id := range m.taskOrder {
			if t := m.tasks[id]; t != nil {
				t.mu.Lock()
				st := t.Status
				t.mu.Unlock()
				if st == StatusDownloading || st == StatusProbing || st == StatusQueued {
					activeIDs = append(activeIDs, id)
				}
			}
		}
		m.mu.RUnlock()
		for _, id := range activeIDs {
			_ = m.PauseTask(id)
		}
	case "resume_all":
		m.mu.RLock()
		var resumeIDs []string
		for _, id := range m.taskOrder {
			if t := m.tasks[id]; t != nil {
				t.mu.Lock()
				st := t.Status
				t.mu.Unlock()
				if st == StatusPaused || st == StatusError || st == StatusQueued {
					resumeIDs = append(resumeIDs, id)
				}
			}
		}
		m.mu.RUnlock()
		for _, id := range resumeIDs {
			_ = m.ResumeTask(id)
		}
	case "clear_completed":
		m.mu.RLock()
		var doneIDs []string
		for _, id := range m.taskOrder {
			if t := m.tasks[id]; t != nil {
				t.mu.Lock()
				st := t.Status
				t.mu.Unlock()
				if st == StatusCompleted || st == StatusCanceled {
					doneIDs = append(doneIDs, id)
				}
			}
		}
		m.mu.RUnlock()
		for _, id := range doneIDs {
			_ = m.DeleteTask(id, false)
		}
	case "delete_selected":
		for _, id := range ids {
			_ = m.DeleteTask(id, deleteFiles)
		}
	case "pause_selected":
		for _, id := range ids {
			_ = m.PauseTask(id)
		}
	case "resume_selected":
		for _, id := range ids {
			_ = m.ResumeTask(id)
		}
	default:
		return fmt.Errorf("unknown bulk action %q", action)
	}
	return nil
}

// UpsertQueue creates or updates a queue configuration.
func (m *Manager) UpsertQueue(q QueueConfig) (*QueueConfig, error) {
	if strings.TrimSpace(q.Name) == "" {
		return nil, errors.New("queue name is required")
	}
	if q.MaxConcurrent <= 0 {
		q.MaxConcurrent = 2
	}
	if q.MaxConcurrent > 16 {
		q.MaxConcurrent = 16
	}

	m.mu.Lock()
	if strings.TrimSpace(q.ID) == "" {
		q.ID = "q-" + newTaskID()[:8]
	}
	if existing, ok := m.queues[q.ID]; ok {
		q.Running = existing.Running
		*existing = q
	} else {
		qc := q
		m.queues[q.ID] = &qc
		m.queueOrder = append(m.queueOrder, q.ID)
	}
	res := *m.queues[q.ID]
	m.mu.Unlock()

	m.saveStateImmediate()
	m.BroadcastEvent(Event{Type: "snapshot", Data: m.Snapshot()})
	return &res, nil
}

// DeleteQueue removes a custom queue and reassigns its tasks to Main Queue.
func (m *Manager) DeleteQueue(id string) error {
	if id == "main" || id == "night" {
		return errors.New("built-in queues cannot be deleted")
	}
	m.mu.Lock()
	if _, ok := m.queues[id]; !ok {
		m.mu.Unlock()
		return errors.New("queue not found")
	}
	delete(m.queues, id)
	for i, qid := range m.queueOrder {
		if qid == id {
			m.queueOrder = append(m.queueOrder[:i], m.queueOrder[i+1:]...)
			break
		}
	}
	for _, t := range m.tasks {
		t.mu.Lock()
		if t.QueueID == id {
			t.QueueID = "main"
		}
		t.mu.Unlock()
	}
	m.mu.Unlock()

	m.saveStateImmediate()
	m.BroadcastEvent(Event{Type: "snapshot", Data: m.Snapshot()})
	return nil
}

// StartQueue marks a queue as running and launches queued downloads up to MaxConcurrent.
func (m *Manager) StartQueue(queueID string) error {
	m.mu.Lock()
	q := m.queues[queueID]
	if q == nil {
		m.mu.Unlock()
		return errors.New("queue not found")
	}
	q.Running = true
	m.mu.Unlock()

	m.scheduleNextQueued()
	m.saveStateImmediate()
	m.BroadcastEvent(Event{Type: "snapshot", Data: m.Snapshot()})
	return nil
}

// StopQueue stops a running queue and pauses its active tasks back to queued state.
func (m *Manager) StopQueue(queueID string) error {
	m.mu.Lock()
	q := m.queues[queueID]
	if q == nil {
		m.mu.Unlock()
		return errors.New("queue not found")
	}
	q.Running = false
	var toPause []*DownloadTask
	for _, id := range m.taskOrder {
		t := m.tasks[id]
		if t == nil {
			continue
		}
		t.mu.Lock()
		if t.QueueID == queueID && t.running {
			t.Status = StatusQueued
			toPause = append(toPause, t)
		}
		t.mu.Unlock()
	}
	m.mu.Unlock()

	for _, t := range toPause {
		t.mu.Lock()
		cancel := t.cancel
		t.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		m.waitTaskStopped(t, 3*time.Second)
	}

	m.saveStateImmediate()
	m.BroadcastEvent(Event{Type: "snapshot", Data: m.Snapshot()})
	return nil
}

func (m *Manager) scheduleNextQueued() {
	m.mu.Lock()
	var toStart []*DownloadTask
	for _, qid := range m.queueOrder {
		q := m.queues[qid]
		if q == nil || !q.Running {
			continue
		}
		activeInQueue := 0
		var candidates []*DownloadTask
		for _, tid := range m.taskOrder {
			t := m.tasks[tid]
			if t == nil {
				continue
			}
			t.mu.Lock()
			if t.QueueID == q.ID {
				if t.running || t.Status == StatusDownloading || t.Status == StatusProbing {
					activeInQueue++
				} else if t.Status == StatusQueued {
					candidates = append(candidates, t)
				}
			}
			t.mu.Unlock()
		}

		slots := q.MaxConcurrent - activeInQueue
		for i := 0; i < slots && i < len(candidates); i++ {
			toStart = append(toStart, candidates[i])
		}

		if activeInQueue == 0 && len(candidates) == 0 && q.AutoStopAtEnd {
			q.Running = false
		}
	}
	m.mu.Unlock()

	for _, t := range toStart {
		_ = m.startTaskInternal(t)
	}
}

// UpdateSettings replaces settings, refreshes HTTP proxy & speed limiters immediately.
func (m *Manager) UpdateSettings(s Settings) Settings {
	m.mu.Lock()
	if s.DefaultConnections < 1 {
		s.DefaultConnections = 1
	}
	if s.DefaultConnections > 32 {
		s.DefaultConnections = 32
	}
	if s.BaseDownloadDir == "" {
		s.BaseDownloadDir = m.settings.BaseDownloadDir
	}
	if len(s.Categories) == 0 {
		s.Categories = m.settings.Categories
	}
	if len(s.MonitoredExtensions) == 0 {
		s.MonitoredExtensions = DefaultMonitoredExtensions()
	}
	if s.Port <= 0 {
		s.Port = m.settings.Port
	}
	if s.Theme != "light" && s.Theme != "dark" {
		s.Theme = m.settings.Theme
	}
	proxyChanged := s.ProxyURL != m.settings.ProxyURL
	m.settings = s
	m.applyGlobalLimiterLocked()
	if proxyChanged {
		m.httpClient = buildHTTPClient(s.ProxyURL)
	}
	out := m.settings
	m.mu.Unlock()

	m.saveStateImmediate()
	m.BroadcastEvent(Event{Type: "snapshot", Data: m.Snapshot()})
	return out
}

// SetSpeedLimit live-updates the global (and optional per-task) speed limiter without restarting downloads.
func (m *Manager) SetSpeedLimit(enabled bool, bytesPerSec int64, taskID string) error {
	if taskID != "" {
		m.mu.RLock()
		t := m.tasks[taskID]
		m.mu.RUnlock()
		if t == nil {
			return errors.New("task not found")
		}
		t.mu.Lock()
		if enabled && bytesPerSec > 0 {
			t.SpeedLimitBPS = bytesPerSec
		} else {
			t.SpeedLimitBPS = 0
		}
		if t.limiter == nil {
			t.limiter = NewLimiter(t.SpeedLimitBPS)
		} else {
			t.limiter.SetRate(t.SpeedLimitBPS)
		}
		t.mu.Unlock()
		m.saveStateImmediate()
		m.broadcastTask(t)
		return nil
	}

	m.mu.Lock()
	m.settings.SpeedLimitEnabled = enabled
	if bytesPerSec > 0 {
		m.settings.GlobalSpeedLimitBPS = bytesPerSec
	}
	m.applyGlobalLimiterLocked()
	m.mu.Unlock()

	m.saveStateImmediate()
	m.BroadcastEvent(Event{Type: "snapshot", Data: m.Snapshot()})
	return nil
}

// GrabSite delegates webpage link discovery using the configured HTTP/proxy client.
func (m *Manager) GrabSite(ctx context.Context, pageURL string, opts GrabOptions) (*GrabResult, error) {
	return GrabSite(ctx, pageURL, opts, m.getHTTPClient(), m.getSettingsSnapshot())
}

// IsMonitoredDownloadURL checks if a URL has a monitored file extension.
func (m *Manager) IsMonitoredDownloadURL(rawURL string) bool {
	settings := m.getSettingsSnapshot()
	fn := extractFilename("", rawURL, "")
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(fn)), ".")
	if ext == "" {
		return false
	}
	for _, candidate := range settings.MonitoredExtensions {
		if strings.EqualFold(strings.TrimPrefix(strings.TrimSpace(candidate), "."), ext) {
			return true
		}
	}
	return false
}

func (m *Manager) waitTaskStopped(t *DownloadTask, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		t.mu.Lock()
		running := t.running
		t.mu.Unlock()
		if !running {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
}

// Shutdown cleanly pauses active tasks, closes all file handles, saves state.json, and stops loops.
func (m *Manager) Shutdown() {
	m.mu.RLock()
	var active []*DownloadTask
	for _, id := range m.taskOrder {
		if t := m.tasks[id]; t != nil {
			t.mu.Lock()
			if t.running {
				t.Status = StatusPaused
				active = append(active, t)
			}
			t.mu.Unlock()
		}
	}
	m.mu.RUnlock()

	m.rootCancel()

	for _, t := range active {
		m.waitTaskStopped(t, 4*time.Second)
	}

	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}

	m.saveStateImmediate()
}

func newTaskID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%d-%s", time.Now().UnixNano(), hex.EncodeToString(b[:]))
}

// SortTasksByCreated returns tasks sorted chronologically (for deterministic testing).
func (m *Manager) SortTasksByCreated() []*DownloadTask {
	snap := m.Snapshot()
	sort.Slice(snap.Tasks, func(i, j int) bool {
		return snap.Tasks[i].CreatedAt.Before(snap.Tasks[j].CreatedAt)
	})
	return snap.Tasks
}
