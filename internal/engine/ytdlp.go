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

type ytDlpJSON struct {
	Title        string          `json:"title"`
	Uploader     string          `json:"uploader"`
	Channel      string          `json:"channel"`
	Duration     float64         `json:"duration"`
	Thumbnail    string          `json:"thumbnail"`
	ExtractorKey string          `json:"extractor_key"`
	Formats      []ytDlpFormat   `json:"formats"`
	Entries      []ytDlpJSON     `json:"entries"`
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

// ProbeVideoStream discovers stream metadata and selectable formats for YouTube, DASH, HLS, and 1,000+ sites.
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

	ytPath, _, err := m.EnsureToolchain(ctx, true, false, nil)
	if err != nil {
		return nil, err
	}

	args := []string{"--dump-single-json", "--no-playlist", "--no-warnings"}
	var cookieFile string
	if cf, cerr := WriteNetscapeCookiesFile(m.configDir, req.CookieEntries, req.Cookies, rawURL); cerr == nil && cf != "" {
		cookieFile = cf
		defer os.Remove(cookieFile)
		args = append(args, "--cookies", cookieFile)
	}
	if strings.TrimSpace(req.Referer) != "" {
		args = append(args, "--referer", req.Referer)
	}
	if ua := strings.TrimSpace(req.UserAgent); ua != "" && !strings.Contains(strings.ToLower(rawURL), "youtu") {
		args = append(args, "--user-agent", ua)
	}
	if strings.TrimSpace(settings.ProxyURL) != "" {
		args = append(args, "--proxy", settings.ProxyURL)
	}
	args = append(args, rawURL)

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

	return &VideoProbeResult{
		IsStream:          true,
		Protocol:          "ytdlp",
		URL:               rawURL,
		Title:             title,
		Uploader:          uploader,
		DurationSec:       meta.Duration,
		Thumbnail:         meta.Thumbnail,
		Extractor:         meta.ExtractorKey,
		Formats:           formats,
		SuggestedFileName: suggested,
		Category:          cat.Name,
		SaveDir:           ResolveSaveDir(settings.BaseDownloadDir, cat),
	}, nil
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
	switch {
	case formatID == "audio-mp3":
		desiredExt = ".mp3"
		args = append(args, "-f", "ba/b", "-x", "--audio-format", "mp3", "--audio-quality", "0")
	case formatID == "audio-m4a":
		desiredExt = ".m4a"
		args = append(args, "-f", "ba[ext=m4a]/ba/b", "-x", "--audio-format", "m4a")
	case strings.HasPrefix(formatID, "height:"):
		h := strings.TrimPrefix(formatID, "height:")
		args = append(args, "-f", fmt.Sprintf("bv*[height<=%s][ext=mp4]+ba[ext=m4a]/bv*[height<=%s]+ba/b[height<=%s]/b", h, h, h), "--merge-output-format", "mp4")
	case formatID == "" || formatID == "best":
		args = append(args, "-f", "bv*[ext=mp4]+ba[ext=m4a]/bv*+ba/b", "--merge-output-format", "mp4")
	default:
		args = append(args, "-f", formatID+"+ba/b", "--merge-output-format", "mp4")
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
		if strings.Contains(line, "[Merger]") || strings.Contains(line, "[ExtractAudio]") || strings.Contains(line, "[Fixup") {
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
