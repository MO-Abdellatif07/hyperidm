package engine

import (
	"context"
	"sync"
	"time"
)

// TaskStatus represents the lifecycle state of a download task.
type TaskStatus string

const (
	StatusProbing     TaskStatus = "probing"
	StatusQueued      TaskStatus = "queued"
	StatusDownloading TaskStatus = "downloading"
	StatusPaused      TaskStatus = "paused"
	StatusMerging     TaskStatus = "merging"
	StatusVerifying   TaskStatus = "verifying"
	StatusCompleted   TaskStatus = "completed"
	StatusError       TaskStatus = "error"
	StatusCanceled    TaskStatus = "canceled"
)

// Segment tracks a byte range [Start, End) and current write cursor.
type Segment struct {
	ID       int    `json:"id"`
	Start    int64  `json:"start"`
	Current  int64  `json:"current"`
	End      int64  `json:"end"`
	State    string `json:"state"` // "pending", "connecting", "downloading", "paused", "completed", "error"
	SpeedBPS int64  `json:"speedBps"`
	Error    string `json:"error,omitempty"`

	lastBytes int64
	lastTime  time.Time
}

// LogEntry records per-download connection, split, retry, and verification events.
type LogEntry struct {
	Time    time.Time `json:"time"`
	Level   string    `json:"level"` // "info", "warn", "error", "success"
	Message string    `json:"message"`
}

// BrowserCookie represents a single cookie exported from Chrome/Edge for Netscape cookie jars.
type BrowserCookie struct {
	Domain         string  `json:"domain"`
	Path           string  `json:"path"`
	Secure         bool    `json:"secure"`
	ExpirationDate float64 `json:"expirationDate"`
	Name           string  `json:"name"`
	Value          string  `json:"value"`
	HostOnly       bool    `json:"hostOnly"`
}

// DownloadTask represents a single managed download with all metadata and segment state.
type DownloadTask struct {
	ID                string            `json:"id"`
	URL               string            `json:"url"`
	FinalURL          string            `json:"finalUrl,omitempty"`
	FileName          string            `json:"fileName"`
	SaveDir           string            `json:"saveDir"`
	TargetPath        string            `json:"targetPath"`
	Category          string            `json:"category"`
	QueueID           string            `json:"queueId"`
	Status            TaskStatus        `json:"status"`
	Protocol          string            `json:"protocol,omitempty"` // "http" | "hls" | "dash" | "ytdlp"
	FormatID          string            `json:"formatId,omitempty"`
	SubtitleLang      string            `json:"subtitleLang,omitempty"`
	EmbedSubtitles    bool              `json:"embedSubtitles,omitempty"`
	AutoSubtitles     bool              `json:"autoSubtitles,omitempty"`
	VideoTitle        string            `json:"videoTitle,omitempty"`
	ThumbnailURL      string            `json:"thumbnailUrl,omitempty"`
	DurationSec       float64           `json:"durationSec,omitempty"`
	TotalSize         int64             `json:"totalSize"` // -1 if unknown
	Downloaded        int64             `json:"downloaded"`
	SpeedBPS          int64             `json:"speedBps"`
	ETASeconds        int64             `json:"etaSeconds"` // -1 if unknown
	AcceptRanges      bool              `json:"acceptRanges"`
	MaxConnections    int               `json:"maxConnections"`
	ActiveConnections int               `json:"activeConnections"`
	SpeedLimitBPS     int64             `json:"speedLimitBps"` // 0 = unlimited
	Headers           map[string]string `json:"headers,omitempty"`
	Cookies           string            `json:"cookies,omitempty"`
	CookieEntries     []BrowserCookie   `json:"cookieEntries,omitempty"`
	Referer           string            `json:"referer,omitempty"`
	UserAgent         string            `json:"userAgent,omitempty"`
	Username          string            `json:"username,omitempty"`
	Password          string            `json:"password,omitempty"`
	ExpectedChecksum  string            `json:"expectedChecksum,omitempty"`
	ChecksumAlgo      string            `json:"checksumAlgo,omitempty"` // "sha256" | "md5"
	ComputedSHA256    string            `json:"computedSha256,omitempty"`
	ComputedMD5       string            `json:"computedMd5,omitempty"`
	ChecksumVerified  *bool             `json:"checksumVerified,omitempty"`
	ContentType       string            `json:"contentType,omitempty"`
	Segments          []*Segment        `json:"segments"`
	Logs              []LogEntry        `json:"logs"`
	Error             string            `json:"error,omitempty"`
	CreatedAt         time.Time         `json:"createdAt"`
	CompletedAt       *time.Time        `json:"completedAt,omitempty"`
	RetryCount        int               `json:"retryCount"`

	mu        sync.Mutex          `json:"-"`
	cancel    context.CancelFunc  `json:"-"`
	limiter   *TokenBucketLimiter `json:"-"`
	lastBytes int64               `json:"-"`
	lastTick  time.Time           `json:"-"`
	emaSpeed  float64             `json:"-"`
	running   bool                `json:"-"`
}

// CategoryRule maps file extensions to a named category and subfolder.
type CategoryRule struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Extensions []string `json:"extensions"`
	SubDir     string   `json:"subDir"`
	Icon       string   `json:"icon"`
}

// QueueConfig defines a download queue and optional daily schedule.
type QueueConfig struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	MaxConcurrent   int    `json:"maxConcurrent"`
	Running         bool   `json:"running"`
	ScheduleEnabled bool   `json:"scheduleEnabled"`
	StartTime       string `json:"startTime"`  // "HH:MM"
	StopTime        string `json:"stopTime"`   // "HH:MM"
	DaysOfWeek      []int  `json:"daysOfWeek"` // 0=Sun..6=Sat
	RetryLimit      int    `json:"retryLimit"`
	AutoStopAtEnd   bool   `json:"autoStopAtEnd"`
}

// Settings holds persisted application preferences.
type Settings struct {
	BaseDownloadDir           string         `json:"baseDownloadDir"`
	DefaultConnections        int            `json:"defaultConnections"`
	GlobalSpeedLimitBPS       int64          `json:"globalSpeedLimitBps"`
	SpeedLimitEnabled         bool           `json:"speedLimitEnabled"`
	ProxyURL                  string         `json:"proxyUrl"`
	DefaultUserAgent          string         `json:"defaultUserAgent"`
	ClipboardMonitor          bool           `json:"clipboardMonitor"`
	AutoCaptureExt            bool           `json:"autoCaptureExt"`
	AutoShowDialogOnIntercept bool           `json:"autoShowDialogOnIntercept"`
	MinInterceptSizeKB        int64          `json:"minInterceptSizeKb"`
	MonitoredExtensions       []string       `json:"monitoredExtensions"`
	AutoResumeOnStartup       bool           `json:"autoResumeOnStartup"`
	LaunchOnWindowsStartup    bool           `json:"launchOnWindowsStartup"`
	CloseToTray               bool           `json:"closeToTray"`
	AutoCheckUpdates          bool           `json:"autoCheckUpdates"`
	Theme                     string         `json:"theme"` // "dark" | "light"
	Port                      int            `json:"port"`
	Categories                []CategoryRule `json:"categories,omitempty"`
}

// SpeedSample captures a 1-second speed measurement for the rolling chart.
type SpeedSample struct {
	Timestamp int64 `json:"ts"`
	SpeedBPS  int64 `json:"speedBps"`
}

// ProbeRequest specifies parameters for probing a remote URL.
type ProbeRequest struct {
	URL           string            `json:"url"`
	Headers       map[string]string `json:"headers,omitempty"`
	Cookies       string            `json:"cookies,omitempty"`
	CookieEntries []BrowserCookie   `json:"cookieEntries,omitempty"`
	Referer       string            `json:"referer,omitempty"`
	UserAgent     string            `json:"userAgent,omitempty"`
	Username      string            `json:"username,omitempty"`
	Password      string            `json:"password,omitempty"`
}

// ProbeResult returns metadata discovered before creating a download task.
type ProbeResult struct {
	URL          string `json:"url"`
	FinalURL     string `json:"finalUrl"`
	FileName     string `json:"fileName"`
	TotalSize    int64  `json:"totalSize"`
	AcceptRanges bool   `json:"acceptRanges"`
	ContentType  string `json:"contentType"`
	Category     string `json:"category"`
	SaveDir      string `json:"saveDir"`
	StatusCode   int    `json:"statusCode"`
	IsStream     bool   `json:"isStream,omitempty"`
	IsWebPage    bool   `json:"isWebPage,omitempty"`
	Protocol     string `json:"protocol,omitempty"`
}

// VideoFormatOption describes one selectable quality/format for HLS or extracted streams.
type VideoFormatOption struct {
	ID         string  `json:"id"`
	Label      string  `json:"label"`
	Protocol   string  `json:"protocol"`
	Ext        string  `json:"ext"`
	Height     int     `json:"height,omitempty"`
	FPS        float64 `json:"fps,omitempty"`
	SizeApprox int64   `json:"sizeApprox,omitempty"`
	VariantURL string  `json:"variantUrl,omitempty"`
	AudioOnly  bool    `json:"audioOnly,omitempty"`
}

// PlaylistEntry describes one selectable video inside a probed playlist or channel.
type PlaylistEntry struct {
	Index       int     `json:"index"`
	ID          string  `json:"id,omitempty"`
	URL         string  `json:"url"`
	Title       string  `json:"title"`
	Uploader    string  `json:"uploader,omitempty"`
	DurationSec float64 `json:"durationSec,omitempty"`
	Thumbnail   string  `json:"thumbnail,omitempty"`
	Unavailable bool    `json:"unavailable,omitempty"`
}

// VideoProbeRequest configures probing a streaming video URL or webpage.
type VideoProbeRequest struct {
	URL             string            `json:"url"`
	Headers         map[string]string `json:"headers,omitempty"`
	Cookies         string            `json:"cookies,omitempty"`
	CookieEntries   []BrowserCookie   `json:"cookieEntries,omitempty"`
	Referer         string            `json:"referer,omitempty"`
	UserAgent       string            `json:"userAgent,omitempty"`
	Title           string            `json:"title,omitempty"`
	IncludePlaylist bool              `json:"includePlaylist,omitempty"`
	PlaylistLimit   int               `json:"playlistLimit,omitempty"`
}

// SubtitleOption describes an available subtitle or auto-caption track.
type SubtitleOption struct {
	Lang  string `json:"lang"`
	Label string `json:"label"`
	Auto  bool   `json:"auto,omitempty"`
}

// VideoProbeResult describes available formats and metadata for a video stream or playlist.
type VideoProbeResult struct {
	IsStream          bool                `json:"isStream"`
	Protocol          string              `json:"protocol"` // "hls" | "dash" | "ytdlp"
	URL               string              `json:"url"`
	Title             string              `json:"title"`
	Uploader          string              `json:"uploader,omitempty"`
	DurationSec       float64             `json:"durationSec,omitempty"`
	Thumbnail         string              `json:"thumbnail,omitempty"`
	Extractor         string              `json:"extractor,omitempty"`
	Formats           []VideoFormatOption `json:"formats"`
	Subtitles         []SubtitleOption    `json:"subtitles,omitempty"`
	SuggestedFileName string              `json:"suggestedFileName"`
	Category          string              `json:"category"`
	SaveDir           string              `json:"saveDir"`
	IsPlaylist        bool                `json:"isPlaylist,omitempty"`
	PlaylistCount     int                 `json:"playlistCount,omitempty"`
	Entries           []PlaylistEntry     `json:"entries,omitempty"`
	HasPlaylist       bool                `json:"hasPlaylist,omitempty"`
	PlaylistURL       string              `json:"playlistUrl,omitempty"`
}

// ToolchainStatus reports installation status for yt-dlp and ffmpeg.
type ToolchainStatus struct {
	YtDlpInstalled  bool   `json:"ytDlpInstalled"`
	YtDlpPath       string `json:"ytDlpPath,omitempty"`
	YtDlpVersion    string `json:"ytDlpVersion,omitempty"`
	FFmpegInstalled bool   `json:"ffmpegInstalled"`
	FFmpegPath      string `json:"ffmpegPath,omitempty"`
	Installing      bool   `json:"installing"`
	Message         string `json:"message,omitempty"`
}

// UpdateCheckResult describes the outcome of comparing AppVersion against the latest GitHub Release.
type UpdateCheckResult struct {
	CurrentVersion  string    `json:"currentVersion"`
	LatestVersion   string    `json:"latestVersion"`
	UpdateAvailable bool      `json:"updateAvailable"`
	ReleaseName     string    `json:"releaseName,omitempty"`
	ReleaseNotes    string    `json:"releaseNotes,omitempty"`
	ReleaseURL      string    `json:"releaseUrl,omitempty"`
	AssetName       string    `json:"assetName,omitempty"`
	AssetURL        string    `json:"assetUrl,omitempty"`
	AssetSize       int64     `json:"assetSize,omitempty"`
	PublishedAt     string    `json:"publishedAt,omitempty"`
	CheckedAt       time.Time `json:"checkedAt"`
}

// AddDownloadRequest contains all options for creating a new download task.
type AddDownloadRequest struct {
	URL              string            `json:"url"`
	FileName         string            `json:"fileName,omitempty"`
	SaveDir          string            `json:"saveDir,omitempty"`
	Category         string            `json:"category,omitempty"`
	QueueID          string            `json:"queueId,omitempty"`
	Protocol         string            `json:"protocol,omitempty"`
	FormatID         string            `json:"formatId,omitempty"`
	SubtitleLang     string            `json:"subtitleLang,omitempty"`
	EmbedSubtitles   bool              `json:"embedSubtitles,omitempty"`
	AutoSubtitles    bool              `json:"autoSubtitles,omitempty"`
	VideoTitle       string            `json:"videoTitle,omitempty"`
	ThumbnailURL     string            `json:"thumbnailUrl,omitempty"`
	DurationSec      float64           `json:"durationSec,omitempty"`
	MaxConnections   int               `json:"maxConnections,omitempty"`
	SpeedLimitBPS    int64             `json:"speedLimitBps,omitempty"`
	StartNow         *bool             `json:"startNow,omitempty"`
	Headers          map[string]string `json:"headers,omitempty"`
	Cookies          string            `json:"cookies,omitempty"`
	CookieEntries    []BrowserCookie   `json:"cookieEntries,omitempty"`
	Referer          string            `json:"referer,omitempty"`
	UserAgent        string            `json:"userAgent,omitempty"`
	Username         string            `json:"username,omitempty"`
	Password         string            `json:"password,omitempty"`
	ExpectedChecksum string            `json:"expectedChecksum,omitempty"`
	ChecksumAlgo     string            `json:"checksumAlgo,omitempty"`
	// Optional pre-probed metadata (avoids double network probe when caller already probed)
	KnownTotalSize    *int64 `json:"knownTotalSize,omitempty"`
	KnownAcceptRanges *bool  `json:"knownAcceptRanges,omitempty"`
	KnownContentType  string `json:"knownContentType,omitempty"`
	KnownFinalURL     string `json:"knownFinalUrl,omitempty"`
}

// StateSnapshot represents the full engine state sent to the UI.
type StateSnapshot struct {
	Tasks        []*DownloadTask `json:"tasks"`
	Queues       []*QueueConfig  `json:"queues"`
	Categories   []CategoryRule  `json:"categories"`
	Settings     Settings        `json:"settings"`
	SpeedHistory []SpeedSample   `json:"speedHistory"`
	GlobalSpeed  int64           `json:"globalSpeedBps"`
	ActiveCount  int             `json:"activeCount"`
	QueuedCount  int             `json:"queuedCount"`
}

// PersistedState is serialized atomically to state.json.
type PersistedState struct {
	Version  int             `json:"version"`
	Tasks    []*DownloadTask `json:"tasks"`
	Queues   []*QueueConfig  `json:"queues"`
	Settings Settings        `json:"settings"`
}

// Event represents an internal pub/sub message pushed to SSE clients.
type Event struct {
	Type string      `json:"type"`
	Data interface{} `json:"data"`
}

// CloneTask creates a lock-safe deep copy of a DownloadTask for JSON responses/persistence.
func (t *DownloadTask) Clone() *DownloadTask {
	t.mu.Lock()
	defer t.mu.Unlock()

	cp := DownloadTask{
		ID:                t.ID,
		URL:               t.URL,
		FinalURL:          t.FinalURL,
		FileName:          t.FileName,
		SaveDir:           t.SaveDir,
		TargetPath:        t.TargetPath,
		Category:          t.Category,
		QueueID:           t.QueueID,
		Status:            t.Status,
		Protocol:          t.Protocol,
		FormatID:          t.FormatID,
		SubtitleLang:      t.SubtitleLang,
		EmbedSubtitles:    t.EmbedSubtitles,
		AutoSubtitles:     t.AutoSubtitles,
		VideoTitle:        t.VideoTitle,
		ThumbnailURL:      t.ThumbnailURL,
		DurationSec:       t.DurationSec,
		TotalSize:         t.TotalSize,
		Downloaded:        t.Downloaded,
		SpeedBPS:          t.SpeedBPS,
		ETASeconds:        t.ETASeconds,
		AcceptRanges:      t.AcceptRanges,
		MaxConnections:    t.MaxConnections,
		ActiveConnections: t.ActiveConnections,
		SpeedLimitBPS:     t.SpeedLimitBPS,
		Cookies:           t.Cookies,
		Referer:           t.Referer,
		UserAgent:         t.UserAgent,
		Username:          t.Username,
		Password:          t.Password,
		ExpectedChecksum:  t.ExpectedChecksum,
		ChecksumAlgo:      t.ChecksumAlgo,
		ComputedSHA256:    t.ComputedSHA256,
		ComputedMD5:       t.ComputedMD5,
		ContentType:       t.ContentType,
		Error:             t.Error,
		CreatedAt:         t.CreatedAt,
		RetryCount:        t.RetryCount,
	}
	if t.CookieEntries != nil {
		cp.CookieEntries = make([]BrowserCookie, len(t.CookieEntries))
		copy(cp.CookieEntries, t.CookieEntries)
	}
	if t.Headers != nil {
		cp.Headers = make(map[string]string, len(t.Headers))
		for k, v := range t.Headers {
			cp.Headers[k] = v
		}
	}
	if t.Segments != nil {
		cp.Segments = make([]*Segment, len(t.Segments))
		for i, s := range t.Segments {
			sc := *s
			cp.Segments[i] = &sc
		}
	}
	if t.Logs != nil {
		cp.Logs = make([]LogEntry, len(t.Logs))
		copy(cp.Logs, t.Logs)
	}
	if t.CompletedAt != nil {
		ct := *t.CompletedAt
		cp.CompletedAt = &ct
	}
	if t.ChecksumVerified != nil {
		cv := *t.ChecksumVerified
		cp.ChecksumVerified = &cv
	}
	return &cp
}

func (t *DownloadTask) AddLog(level, msg string) {
	t.mu.Lock()
	t.addLogLocked(level, msg)
	t.mu.Unlock()
}

func (t *DownloadTask) addLogLocked(level, msg string) {
	t.Logs = append(t.Logs, LogEntry{
		Time:    time.Now(),
		Level:   level,
		Message: msg,
	})
	if len(t.Logs) > 250 {
		t.Logs = t.Logs[len(t.Logs)-250:]
	}
}
