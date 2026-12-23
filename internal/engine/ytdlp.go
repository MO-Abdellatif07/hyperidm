package engine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type ytDlpThumbnail struct {
	URL string `json:"url"`
}

type ytDlpSubTrack struct {
	Name string `json:"name"`
	Ext  string `json:"ext"`
}

type ytDlpJSON struct {
	Type              string                     `json:"_type"`
	ID                string                     `json:"id"`
	URL               string                     `json:"url"`
	WebpageURL        string                     `json:"webpage_url"`
	OriginalURL       string                     `json:"original_url"`
	Title             string                     `json:"title"`
	Uploader          string                     `json:"uploader"`
	Channel           string                     `json:"channel"`
	Duration          float64                    `json:"duration"`
	Thumbnail         string                     `json:"thumbnail"`
	Thumbnails        []ytDlpThumbnail           `json:"thumbnails"`
	ExtractorKey      string                     `json:"extractor_key"`
	PlaylistIndex     int                        `json:"playlist_index"`
	Formats           []ytDlpFormat              `json:"formats"`
	Subtitles         map[string][]ytDlpSubTrack `json:"subtitles"`
	AutomaticCaptions map[string][]ytDlpSubTrack `json:"automatic_captions"`
	Entries           []ytDlpJSON                `json:"entries"`
}

func sanitizeSubtitleLang(raw string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '_' || r == '-' || r == ',' || r == '.' || r == '*' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func formatSubtitleLabel(code string, tracks []ytDlpSubTrack, auto bool) string {
	name := ""
	for _, tr := range tracks {
		if n := strings.TrimSpace(tr.Name); n != "" {
			name = n
			break
		}
	}
	var base string
	if name != "" {
		base = fmt.Sprintf("%s (%s)", name, code)
	} else {
		base = strings.ToUpper(code)
	}
	if auto {
		return base + " (Auto)"
	}
	return base
}

func buildSubtitleOptions(manual, auto map[string][]ytDlpSubTrack) []SubtitleOption {
	var out []SubtitleOption
	seen := make(map[string]bool)

	var manualCodes []string
	for code := range manual {
		c := strings.TrimSpace(code)
		if c == "" {
			continue
		}
		manualCodes = append(manualCodes, c)
	}
	sort.Slice(manualCodes, func(i, j int) bool {
		if manualCodes[i] == "en" {
			return true
		}
		if manualCodes[j] == "en" {
			return false
		}
		return manualCodes[i] < manualCodes[j]
	})
	for _, code := range manualCodes {
		seen[code] = true
		out = append(out, SubtitleOption{
			Lang:  code,
			Label: formatSubtitleLabel(code, manual[code], false),
			Auto:  false,
		})
	}

	priority := []string{"en", "ar", "es", "fr", "de", "ja", "ko", "zh", "pt", "ru", "it", "tr", "hi"}
	prioRank := make(map[string]int, len(priority))
	for i, p := range priority {
		prioRank[p] = i + 1
	}

	var autoCodes []string
	for code := range auto {
		c := strings.TrimSpace(code)
		if c == "" || seen[c] {
			continue
		}
		autoCodes = append(autoCodes, c)
	}
	sort.Slice(autoCodes, func(i, j int) bool {
		ri := prioRank[autoCodes[i]]
		rj := prioRank[autoCodes[j]]
		if ri != 0 || rj != 0 {
			if ri == 0 {
				return false
			}
			if rj == 0 {
				return true
			}
			return ri < rj
		}
		return autoCodes[i] < autoCodes[j]
	})
	const maxAuto = 20
	for i, code := range autoCodes {
		if i >= maxAuto {
			break
		}
		out = append(out, SubtitleOption{
			Lang:  code,
			Label: formatSubtitleLabel(code, auto[code], true),
			Auto:  true,
		})
	}
	return out
}

type ytDlpFormat struct {
	FormatID       string  `json:"format_id"`
	Ext            string  `json:"ext"`
	Height         int     `json:"height"`
	FPS            float64 `json:"fps"`
	Filesize       int64   `json:"filesize"`
	FilesizeApprox int64   `json:"filesize_approx"`
	VCodec         string  `json:"vcodec"`
	ACodec         string  `json:"acodec"`
	TBR            float64 `json:"tbr"`
}

// DefaultPlaylistFormatOptions returns shared quality presets for playlist batch downloads.
func DefaultPlaylistFormatOptions() []VideoFormatOption {
	return []VideoFormatOption{
		{ID: "best", Label: "Best Available Quality (MP4 Video + Audio)", Protocol: "ytdlp", Ext: "mp4"},
		{ID: "height:2160", Label: "2160p 4K UHD (MP4)", Protocol: "ytdlp", Ext: "mp4", Height: 2160},
		{ID: "height:1440", Label: "1440p 2K QHD (MP4)", Protocol: "ytdlp", Ext: "mp4", Height: 1440},
		{ID: "height:1080", Label: "1080p Full HD (MP4)", Protocol: "ytdlp", Ext: "mp4", Height: 1080},
		{ID: "height:720", Label: "720p HD (MP4)", Protocol: "ytdlp", Ext: "mp4", Height: 720},
		{ID: "height:480", Label: "480p (MP4)", Protocol: "ytdlp", Ext: "mp4", Height: 480},
		{ID: "height:360", Label: "360p (MP4)", Protocol: "ytdlp", Ext: "mp4", Height: 360},
		{ID: "audio-mp3", Label: "Audio Only — MP3 (320 kbps)", Protocol: "ytdlp", Ext: "mp3", AudioOnly: true},
		{ID: "audio-m4a", Label: "Audio Only — M4A (Original)", Protocol: "ytdlp", Ext: "m4a", AudioOnly: true},
	}
}

func isHTTPURL(s string) bool {
	l := strings.ToLower(strings.TrimSpace(s))
	return strings.HasPrefix(l, "http://") || strings.HasPrefix(l, "https://")
}

func pickThumbnail(direct string, list []ytDlpThumbnail) string {
	if strings.TrimSpace(direct) != "" {
		return strings.TrimSpace(direct)
	}
	for i := len(list) - 1; i >= 0; i-- {
		if u := strings.TrimSpace(list[i].URL); u != "" {
			return u
		}
	}
	return ""
}

func parseYtDlpPlaylistJSON(data []byte, rawURL, fallbackTitle string, settings Settings) (*VideoProbeResult, error) {
	var meta ytDlpJSON
	if err := json.Unmarshal(data, &meta); err != nil {
		return nil, fmt.Errorf("failed to parse playlist metadata: %w", err)
	}

	extractor := strings.TrimSpace(meta.ExtractorKey)
	isYouTube := strings.Contains(strings.ToLower(extractor), "youtube") || strings.Contains(strings.ToLower(rawURL), "youtu")

	const maxEntries = 500
	var entries []PlaylistEntry
	var flatten func(list []ytDlpJSON)
	flatten = func(list []ytDlpJSON) {
		for _, item := range list {
			if len(entries) >= maxEntries {
				return
			}
			if len(item.Entries) > 0 && item.Type == "playlist" {
				flatten(item.Entries)
				continue
			}
			if len(item.Entries) > 0 {
				flatten(item.Entries)
				continue
			}
			entryURL := ""
			switch {
			case isHTTPURL(item.WebpageURL):
				entryURL = strings.TrimSpace(item.WebpageURL)
			case isHTTPURL(item.URL):
				entryURL = strings.TrimSpace(item.URL)
			case isHTTPURL(item.OriginalURL):
				entryURL = strings.TrimSpace(item.OriginalURL)
			case isYouTube && strings.TrimSpace(item.ID) != "":
				entryURL = "https://www.youtube.com/watch?v=" + strings.TrimSpace(item.ID)
			}
			if entryURL == "" {
				continue
			}
			title := strings.TrimSpace(item.Title)
			if title == "" {
				title = fmt.Sprintf("Video %d", len(entries)+1)
			}
			lowerTitle := strings.ToLower(title)
			unavail := lowerTitle == "[deleted video]" || lowerTitle == "[private video]" || lowerTitle == "[unavailable video]"
			uploader := strings.TrimSpace(item.Uploader)
			if uploader == "" {
				uploader = strings.TrimSpace(item.Channel)
			}
			idx := item.PlaylistIndex
			if idx <= 0 {
				idx = len(entries) + 1
			}
			entries = append(entries, PlaylistEntry{
				Index:       idx,
				ID:          strings.TrimSpace(item.ID),
				URL:         entryURL,
				Title:       title,
				Uploader:    uploader,
				DurationSec: item.Duration,
				Thumbnail:   pickThumbnail(item.Thumbnail, item.Thumbnails),
				Unavailable: unavail,
			})
		}
	}
	flatten(meta.Entries)

	title := strings.TrimSpace(meta.Title)
	if title == "" {
		title = strings.TrimSpace(fallbackTitle)
	}
	if title == "" {
		title = "Playlist"
	}
	uploader := strings.TrimSpace(meta.Uploader)
	if uploader == "" {
		uploader = strings.TrimSpace(meta.Channel)
	}
	topThumb := pickThumbnail(meta.Thumbnail, meta.Thumbnails)
	if topThumb == "" && len(entries) > 0 {
		topThumb = entries[0].Thumbnail
	}
	suggested := SanitizeWindowsFilename(title)
	cat := DetectCategory("video.mp4", settings.Categories)

	return &VideoProbeResult{
		IsStream:          true,
		IsPlaylist:        true,
		Protocol:          "ytdlp",
		URL:               rawURL,
		Title:             title,
		Uploader:          uploader,
		Thumbnail:         topThumb,
		Extractor:         extractor,
		Formats:           DefaultPlaylistFormatOptions(),
		Entries:           entries,
		PlaylistCount:     len(entries),
		SuggestedFileName: suggested,
		Category:          cat.Name,
		SaveDir:           ResolveSaveDir(settings.BaseDownloadDir, cat),
	}, nil
}

// ProbeVideoStream discovers stream metadata and selectable formats for YouTube, DASH, HLS, playlists, and 1,000+ sites.
func (m *Manager) ProbeVideoStream(ctx context.Context, req VideoProbeRequest) (*VideoProbeResult, error) {
	rawURL := strings.TrimSpace(req.URL)
	if rawURL == "" {
		return nil, errors.New("stream URL is required")
	}
	settings := m.getSettingsSnapshot()
	proto := ClassifyURLProtocol(rawURL, "")

	// Fast native pure-Go probe for single-playlist HLS streams
	if proto == "hls" {
		if hlsInfo, err := ProbeHLS(ctx, rawURL, ProbeRequest{
			URL:       rawURL,
			Headers:   req.Headers,
			Cookies:   req.Cookies,
			Referer:   req.Referer,
			UserAgent: req.UserAgent,
		}, m.getHTTPClient(), settings); err == nil {
			title := strings.TrimSpace(req.Title)
			suggested := hlsInfo.SuggestedName
			if title != "" {
				suggested = SanitizeWindowsFilename(title + ".mp4")
			} else {
				title = strings.TrimSuffix(suggested, filepath.Ext(suggested))
			}
			outProto := "hls"
			if hlsInfo.HasSeparateAudio {
				outProto = "ytdlp"
			}
			cat := DetectCategory(suggested, settings.Categories)
			return &VideoProbeResult{
				IsStream:          true,
				Protocol:          outProto,
				URL:               rawURL,
				Title:             title,
				DurationSec:       hlsInfo.TotalDuration,
				Extractor:         "HLS",
				Formats:           hlsInfo.Formats,
				SuggestedFileName: suggested,
				Category:          cat.Name,
				SaveDir:           ResolveSaveDir(settings.BaseDownloadDir, cat),
			}, nil
		}
		// Fall back to yt-dlp if native HLS fetch failed
	}

	// Fast native pure-Go probe for VOD non-DRM MPEG-DASH manifests
	if proto == "dash" {
		if dashInfo, err := ProbeDASH(ctx, rawURL, ProbeRequest{
			URL:       rawURL,
			Headers:   req.Headers,
			Cookies:   req.Cookies,
			Referer:   req.Referer,
			UserAgent: req.UserAgent,
		}, m.getHTTPClient(), settings); err == nil && !dashInfo.IsLive && !dashInfo.HasDRM && len(dashInfo.Formats) > 0 {
			title := strings.TrimSpace(req.Title)
			suggested := dashInfo.SuggestedName
			if title != "" {
				suggested = SanitizeWindowsFilename(title + ".mp4")
			} else {
				title = strings.TrimSuffix(suggested, filepath.Ext(suggested))
			}
			cat := DetectCategory(suggested, settings.Categories)
			return &VideoProbeResult{
				IsStream:          true,
				Protocol:          "dash",
				URL:               rawURL,
				Title:             title,
				DurationSec:       dashInfo.TotalDuration,
				Extractor:         "DASH",
				Formats:           dashInfo.Formats,
				SuggestedFileName: suggested,
				Category:          cat.Name,
				SaveDir:           ResolveSaveDir(settings.BaseDownloadDir, cat),
			}, nil
		}
		// Fall back to yt-dlp if native DASH fetch failed or requires DRM/live handling
	}

	ytPath, _, err := m.EnsureToolchain(ctx, true, false, nil)
	if err != nil {
		return nil, err
	}

	var cookieFile string
	if cf, cerr := WriteNetscapeCookiesFile(m.configDir, req.CookieEntries, req.Cookies, rawURL); cerr == nil && cf != "" {
		cookieFile = cf
		defer os.Remove(cookieFile)
	}

	appendCommonArgs := func(base []string) []string {
		if cookieFile != "" {
			base = append(base, "--cookies", cookieFile)
		}
		if strings.TrimSpace(req.Referer) != "" {
			base = append(base, "--referer", req.Referer)
		}
		if ua := strings.TrimSpace(req.UserAgent); ua != "" && !strings.Contains(strings.ToLower(rawURL), "youtu") {
			base = append(base, "--user-agent", ua)
		}
		if strings.TrimSpace(settings.ProxyURL) != "" {
			base = append(base, "--proxy", settings.ProxyURL)
		}
		return append(base, rawURL)
	}

	autoPlaylist, companionPlaylistURL := IsPlaylistOrChannelURL(rawURL)
	if req.IncludePlaylist || autoPlaylist {
		limit := req.PlaylistLimit
		if limit <= 0 {
			limit = 200
		}
		if limit > 500 {
			limit = 500
		}
		plArgs := appendCommonArgs([]string{
			"--dump-single-json",
			"--flat-playlist",
			"--no-warnings",
			"--playlist-end", strconv.Itoa(limit),
		})
		plCtx, plCancel := context.WithTimeout(ctx, 60*time.Second)
		cmd := exec.CommandContext(plCtx, ytPath, plArgs...)
		configureSubprocess(cmd)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		runErr := cmd.Run()
		plCancel()
		if runErr != nil {
			errMsg := strings.TrimSpace(stderr.String())
			if errMsg == "" {
				errMsg = runErr.Error()
			}
			return nil, fmt.Errorf("playlist probe failed: %s", errMsg)
		}
		plRes, parseErr := parseYtDlpPlaylistJSON(stdout.Bytes(), rawURL, req.Title, settings)
		if parseErr != nil {
			return nil, parseErr
		}
		if len(plRes.Entries) > 0 {
			return plRes, nil
		}
	}

	args := appendCommonArgs([]string{"--dump-single-json", "--no-playlist", "--no-warnings"})

	probeCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()

	cmd := exec.CommandContext(probeCtx, ytPath, args...)
	configureSubprocess(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		errMsg := strings.TrimSpace(stderr.String())
		if errMsg == "" {
			errMsg = err.Error()
		}
		return nil, fmt.Errorf("video probe failed: %s", errMsg)
	}

	var meta ytDlpJSON
	if err := json.Unmarshal(stdout.Bytes(), &meta); err != nil {
		return nil, fmt.Errorf("failed to parse video metadata: %w", err)
	}
	if meta.Title == "" && len(meta.Entries) > 0 {
		meta = meta.Entries[0]
	}

	title := strings.TrimSpace(meta.Title)
	if title == "" {
		title = strings.TrimSpace(req.Title)
	}
	if title == "" {
		title = "video"
	}
	uploader := meta.Uploader
	if uploader == "" {
		uploader = meta.Channel
	}

	formats := buildVideoFormatOptions(meta.Formats, meta.Duration)
	suggested := SanitizeWindowsFilename(title + ".mp4")
	cat := DetectCategory(suggested, settings.Categories)

	res := &VideoProbeResult{
		IsStream:          true,
		Protocol:          "ytdlp",
		URL:               rawURL,
		Title:             title,
		Uploader:          uploader,
		DurationSec:       meta.Duration,
		Thumbnail:         meta.Thumbnail,
		Extractor:         meta.ExtractorKey,
		Formats:           formats,
		Subtitles:         buildSubtitleOptions(meta.Subtitles, meta.AutomaticCaptions),
		SuggestedFileName: suggested,
		Category:          cat.Name,
		SaveDir:           ResolveSaveDir(settings.BaseDownloadDir, cat),
	}
	if companionPlaylistURL != "" {
		res.HasPlaylist = true
		res.PlaylistURL = companionPlaylistURL
	}
	return res, nil
}

func estimateFormatSize(f ytDlpFormat, duration float64) int64 {
	if f.Filesize > 0 {
		return f.Filesize
	}
	if f.FilesizeApprox > 0 {
		return f.FilesizeApprox
	}
	if f.TBR > 0 && duration > 0 {
		return int64((f.TBR * 1000.0 / 8.0) * duration)
	}
	return 0
}

func heightLabel(h int) string {
	switch {
	case h >= 2160:
		return fmt.Sprintf("%dp 4K UHD (MP4)", h)
	case h >= 1440:
		return fmt.Sprintf("%dp 2K QHD (MP4)", h)
	case h >= 1080:
		return fmt.Sprintf("%dp Full HD (MP4)", h)
	case h >= 720:
		return fmt.Sprintf("%dp HD (MP4)", h)
	default:
		return fmt.Sprintf("%dp (MP4)", h)
	}
}

func buildVideoFormatOptions(rawFormats []ytDlpFormat, duration float64) []VideoFormatOption {
	var bestAudioSize int64
	byHeight := make(map[int]ytDlpFormat)
	byHeightSize := make(map[int]int64)

	for _, f := range rawFormats {
		sz := estimateFormatSize(f, duration)
		isAudio := f.ACodec != "" && f.ACodec != "none" && (f.VCodec == "" || f.VCodec == "none")
		if isAudio && sz > bestAudioSize {
			bestAudioSize = sz
		}
		if f.Height > 0 && (f.VCodec != "none") {
			existing, ok := byHeight[f.Height]
			// Prefer mp4/higher bitrate representation for size estimate
			prefer := !ok ||
				(f.Ext == "mp4" && existing.Ext != "mp4") ||
				(f.Ext == existing.Ext && f.TBR > existing.TBR)
			if prefer {
				byHeight[f.Height] = f
				byHeightSize[f.Height] = sz
			}
		}
	}

	var heights []int
	for h := range byHeight {
		heights = append(heights, h)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(heights)))

	opts := []VideoFormatOption{{
		ID:       "best",
		Label:    "Best Available Quality (MP4 Video + Audio)",
		Protocol: "ytdlp",
		Ext:      "mp4",
	}}
	for _, h := range heights {
		vf := byHeight[h]
		approx := byHeightSize[h]
		if vf.ACodec == "none" && bestAudioSize > 0 && approx > 0 {
			approx += bestAudioSize
		}
		opts = append(opts, VideoFormatOption{
			ID:         fmt.Sprintf("height:%d", h),
			Label:      heightLabel(h),
			Protocol:   "ytdlp",
			Ext:        "mp4",
			Height:     h,
			FPS:        vf.FPS,
			SizeApprox: approx,
		})
	}

	opts = append(opts,
		VideoFormatOption{
			ID:         "audio-mp3",
			Label:      "Audio Only — MP3 (320 kbps)",
			Protocol:   "ytdlp",
			Ext:        "mp3",
			SizeApprox: bestAudioSize,
			AudioOnly:  true,
		},
		VideoFormatOption{
			ID:         "audio-m4a",
			Label:      "Audio Only — M4A (Original)",
			Protocol:   "ytdlp",
			Ext:        "m4a",
			SizeApprox: bestAudioSize,
			AudioOnly:  true,
		},
	)
	return opts
}

type ytDlpProgress struct {
	Downloaded int64
	Total      int64
	SpeedBPS   int64
	ETASec     int64
	FragIdx    int
	FragCount  int
}

func parseFlexInt64(s string) int64 {
	s = strings.TrimSpace(s)
	if s == "" || s == "NA" || s == "None" || s == "unknown" {
		return -1
	}
	if v, err := strconv.ParseInt(s, 10, 64); err == nil {
		return v
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return int64(f)
	}
	return -1
}

// parseYtDlpProgress parses "HYPERIDM|downloaded|total|total_est|speed|eta|frag_idx|frag_count".
func parseYtDlpProgress(line string) (ytDlpProgress, bool) {
	if !strings.HasPrefix(line, "HYPERIDM|") {
		return ytDlpProgress{}, false
	}
	parts := strings.Split(strings.TrimSpace(line), "|")
	if len(parts) < 8 {
		return ytDlpProgress{}, false
	}
	dl := parseFlexInt64(parts[1])
	tot := parseFlexInt64(parts[2])
	est := parseFlexInt64(parts[3])
	if tot <= 0 && est > 0 {
		tot = est
	}
	spd := parseFlexInt64(parts[4])
	if spd < 0 {
		spd = 0
	}
	eta := parseFlexInt64(parts[5])
	fi := int(parseFlexInt64(parts[6]))
	fc := int(parseFlexInt64(parts[7]))
	if dl < 0 {
		dl = 0
	}
	return ytDlpProgress{
		Downloaded: dl,
		Total:      tot,
		SpeedBPS:   spd,
		ETASec:     eta,
		FragIdx:    fi,
		FragCount:  fc,
	}, true
}

func (m *Manager) downloadYTDLP(ctx context.Context, task *DownloadTask) error {
	ytPath, ffmpegPath, err := m.EnsureToolchain(ctx, true, true, func(msg string) {
		task.AddLog("info", msg)
	})
	if err != nil {
		return err
	}

	task.mu.Lock()
	rawURL := task.URL
	formatID := strings.TrimSpace(task.FormatID)
	subLang := sanitizeSubtitleLang(task.SubtitleLang)
	embedSubs := task.EmbedSubtitles
	autoSubs := task.AutoSubtitles
	targetPath := task.TargetPath
	maxConns := task.MaxConnections
	cookies := task.Cookies
	cookieEntries := task.CookieEntries
	referer := task.Referer
	ua := task.UserAgent
	taskLimit := task.SpeedLimitBPS
	task.mu.Unlock()

	if maxConns < 1 {
		maxConns = 4
	}
	if maxConns > 16 {
		maxConns = 16
	}

	settings := m.getSettingsSnapshot()

	args := []string{
		"--no-playlist",
		"--no-simulate",
		"--progress",
		"--newline",
		"--continue",
		"--no-warnings",
		"--concurrent-fragments", strconv.Itoa(maxConns),
		"--progress-template", "download:HYPERIDM|%(progress.downloaded_bytes)s|%(progress.total_bytes)s|%(progress.total_bytes_estimate)s|%(progress.speed)s|%(progress.eta)s|%(progress.fragment_index)s|%(progress.fragment_count)s",
		"--print", "after_move:HYPERIDM_OUT:%(filepath)s",
	}

	if ffmpegPath != "" {
		args = append(args, "--ffmpeg-location", filepath.Dir(ffmpegPath))
	}

	// Ensure target extension aligns with chosen format
	desiredExt := ".mp4"
	isAudioOnly := false
	switch {
	case formatID == "audio-mp3":
		desiredExt = ".mp3"
		isAudioOnly = true
		args = append(args, "-f", "ba/b", "-x", "--audio-format", "mp3", "--audio-quality", "0")
	case formatID == "audio-m4a":
		desiredExt = ".m4a"
		isAudioOnly = true
		args = append(args, "-f", "ba[ext=m4a]/ba/b", "-x", "--audio-format", "m4a")
	case strings.HasPrefix(formatID, "height:"):
		h := strings.TrimPrefix(formatID, "height:")
		args = append(args, "-f", fmt.Sprintf("bv*[height<=%s][ext=mp4]+ba[ext=m4a]/bv*[height<=%s]+ba/b[height<=%s]/b", h, h, h), "--merge-output-format", "mp4")
	case formatID == "" || formatID == "best":
		args = append(args, "-f", "bv*[ext=mp4]+ba[ext=m4a]/bv*+ba/b", "--merge-output-format", "mp4")
	default:
		args = append(args, "-f", formatID+"+ba/b", "--merge-output-format", "mp4")
	}

	if subLang != "" && !isAudioOnly {
		args = append(args, "--write-subs", "--sub-langs", subLang)
		if autoSubs {
			args = append(args, "--write-auto-subs")
		}
		if embedSubs {
			args = append(args, "--embed-subs")
		}
		task.AddLog("info", fmt.Sprintf("Subtitles enabled (lang=%s, auto=%v, embed=%v)", subLang, autoSubs, embedSubs))
	}

	targetStem := strings.TrimSuffix(targetPath, filepath.Ext(targetPath))
	curExt := strings.ToLower(filepath.Ext(targetPath))
	if curExt != desiredExt {
		targetPath = targetStem + desiredExt
		task.mu.Lock()
		task.TargetPath = targetPath
		task.FileName = filepath.Base(targetPath)
		task.mu.Unlock()
	}

	outTemplate := strings.ReplaceAll(targetStem, "%", "%%") + ".%(ext)s"
	args = append(args, "-o", outTemplate)

	var cookieFile string
	if cf, cerr := WriteNetscapeCookiesFile(m.configDir, cookieEntries, cookies, rawURL); cerr == nil && cf != "" {
		cookieFile = cf
		defer os.Remove(cookieFile)
		args = append(args, "--cookies", cookieFile)
	}
	if strings.TrimSpace(referer) != "" {
		args = append(args, "--referer", referer)
	}
	if uaTrim := strings.TrimSpace(ua); uaTrim != "" && !strings.Contains(strings.ToLower(rawURL), "youtu") {
		args = append(args, "--user-agent", uaTrim)
	}
	if strings.TrimSpace(settings.ProxyURL) != "" {
		args = append(args, "--proxy", settings.ProxyURL)
	}

	effectiveLimit := taskLimit
	if settings.SpeedLimitEnabled && settings.GlobalSpeedLimitBPS > 0 {
		if effectiveLimit <= 0 || settings.GlobalSpeedLimitBPS < effectiveLimit {
			effectiveLimit = settings.GlobalSpeedLimitBPS
		}
	}
	if effectiveLimit > 0 {
		args = append(args, "--limit-rate", strconv.FormatInt(effectiveLimit, 10))
	}

	args = append(args, rawURL)

	task.mu.Lock()
	task.AcceptRanges = true
	task.ActiveConnections = maxConns
	task.Segments = []*Segment{{
		ID:       1,
		Start:    0,
		Current:  0,
		End:      100,
		State:    "downloading",
		lastTime: time.Now(),
	}}
	task.addLogLocked("info", fmt.Sprintf("Starting universal stream extractor (format=%s, fragments=%d)", formatID, maxConns))
	task.mu.Unlock()
	m.broadcastTask(task)

	cmd := exec.CommandContext(ctx, ytPath, args...)
	configureSubprocess(cmd)

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return err
	}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("failed to launch yt-dlp: %w", err)
	}

	var stderrBuf []string
	var errMu sync.Mutex
	var actualOutputPath string
	var outMu sync.Mutex

	scanDone := make(chan struct{})
	go func() {
		defer close(scanDone)
		sc := bufio.NewScanner(stderrPipe)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			errMu.Lock()
			if len(stderrBuf) < 20 {
				stderrBuf = append(stderrBuf, line)
			}
			errMu.Unlock()
			task.AddLog("warn", line)
		}
	}()

	sc := bufio.NewScanner(stdoutPipe)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if p, ok := parseYtDlpProgress(line); ok {
			task.mu.Lock()
			task.Downloaded = p.Downloaded
			if p.Total > 0 {
				task.TotalSize = p.Total
			}
			if p.SpeedBPS > 0 {
				task.SpeedBPS = p.SpeedBPS
				task.emaSpeed = float64(p.SpeedBPS)
			}
			task.ETASeconds = p.ETASec
			if p.FragCount > 0 {
				task.Segments[0].End = int64(p.FragCount)
				task.Segments[0].Current = int64(p.FragIdx)
			} else if p.Total > 0 {
				task.Segments[0].End = p.Total
				task.Segments[0].Current = p.Downloaded
			}
			task.Segments[0].State = "downloading"
			task.Segments[0].SpeedBPS = p.SpeedBPS
			task.mu.Unlock()
			continue
		}
		if strings.HasPrefix(line, "HYPERIDM_OUT:") {
			outPath := strings.TrimSpace(strings.TrimPrefix(line, "HYPERIDM_OUT:"))
			if outPath != "" {
				outMu.Lock()
				actualOutputPath = outPath
				outMu.Unlock()
			}
			continue
		}
		if strings.Contains(line, "[Merger]") || strings.Contains(line, "[ExtractAudio]") || strings.Contains(line, "[EmbedSubtitle]") || strings.Contains(line, "[Fixup") {
			task.mu.Lock()
			task.Status = StatusMerging
			task.addLogLocked("info", line)
			task.mu.Unlock()
			m.broadcastTask(task)
			continue
		}
		task.AddLog("info", line)
	}

	<-scanDone
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if waitErr != nil {
		errMu.Lock()
		tail := strings.Join(stderrBuf, " | ")
		errMu.Unlock()
		if tail != "" {
			return fmt.Errorf("stream download failed: %s", tail)
		}
		return fmt.Errorf("stream download failed: %w", waitErr)
	}

	outMu.Lock()
	finalPath := actualOutputPath
	outMu.Unlock()
	if finalPath == "" {
		finalPath = targetPath
	}

	info, serr := os.Stat(finalPath)
	if serr != nil {
		return fmt.Errorf("output file missing after extraction: %w", serr)
	}

	task.mu.Lock()
	task.TargetPath = finalPath
	task.FileName = filepath.Base(finalPath)
	task.TotalSize = info.Size()
	task.Downloaded = info.Size()
	if len(task.Segments) > 0 {
		task.Segments[0].State = "completed"
		task.Segments[0].Current = task.Segments[0].End
		task.Segments[0].SpeedBPS = 0
	}
	task.mu.Unlock()
	return nil
}
