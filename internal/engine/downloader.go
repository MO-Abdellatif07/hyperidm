package engine

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	// MinSplitSize is the minimum segment size (256 KB); work-stealing occurs when a segment has >= 2*MinSplitSize remaining.
	MinSplitSize int64 = 256 * 1024
	readChunk          = 32 * 1024
	maxSegRetry        = 5
)

var errRangeIgnored = errors.New("server ignored Range header and returned 200 OK")

func buildHTTPClient(proxyURL string) *http.Client {
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConns:          128,
		MaxIdleConnsPerHost:   64,
		IdleConnTimeout:       60 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
	}

	raw := strings.TrimSpace(proxyURL)
	if raw != "" {
		if !strings.Contains(raw, "://") {
			raw = "http://" + raw
		}
		if u, err := url.Parse(raw); err == nil {
			if strings.EqualFold(u.Scheme, "socks5h") {
				u.Scheme = "socks5"
			}
			tr.Proxy = http.ProxyURL(u)
		}
	}

	return &http.Client{
		Transport: tr,
	}
}

func (m *Manager) runDownloadTask(ctx context.Context, task *DownloadTask) {
	defer func() {
		task.mu.Lock()
		task.running = false
		task.ActiveConnections = 0
		task.SpeedBPS = 0
		task.ETASeconds = -1
		task.mu.Unlock()

		m.saveStateImmediate()
		m.broadcastTask(task)
		m.scheduleNextQueued()
	}()

	task.mu.Lock()
	if task.SaveDir == "" {
		cat := DetectCategory(task.FileName, m.settings.Categories)
		task.Category = cat.Name
		task.SaveDir = ResolveSaveDir(m.settings.BaseDownloadDir, cat)
	}
	if task.TargetPath == "" {
		finalName, finalPath := DeduplicatePath(task.SaveDir, task.FileName)
		task.FileName = finalName
		task.TargetPath = finalPath
	}
	if err := os.MkdirAll(task.SaveDir, 0755); err != nil {
		task.Status = StatusError
		task.Error = fmt.Sprintf("failed to create download directory: %v", err)
		task.addLogLocked("error", task.Error)
		task.mu.Unlock()
		return
	}
	if task.MaxConnections <= 0 {
		task.MaxConnections = m.settings.DefaultConnections
		if task.MaxConnections <= 0 {
			task.MaxConnections = 8
		}
	}
	if task.MaxConnections > 32 {
		task.MaxConnections = 32
	}
	if task.limiter == nil {
		task.limiter = NewLimiter(task.SpeedLimitBPS)
	} else {
		task.limiter.SetRate(task.SpeedLimitBPS)
	}

	protocol := task.Protocol
	if protocol == "" {
		protocol = ClassifyURLProtocol(task.URL, task.ContentType)
		task.Protocol = protocol
	}

	needProbe := task.TotalSize == 0 && len(task.Segments) == 0 && !task.AcceptRanges
	// Actually TotalSize == -1 means unknown after probing; only probe if TotalSize < -1 or Probing status or freshly added without probe
	if task.Status == StatusProbing {
		needProbe = true
	}
	if protocol == "hls" || protocol == "dash" || protocol == "ytdlp" {
		needProbe = false
	}
	task.mu.Unlock()

	client := m.getHTTPClient()

	if needProbe {
		task.AddLog("info", "Probing remote URL metadata and range support...")
		probeCtx, cancelProbe := context.WithTimeout(ctx, 25*time.Second)
		res, err := ProbeURL(probeCtx, ProbeRequest{
			URL:       task.URL,
			Headers:   task.Headers,
			Cookies:   task.Cookies,
			Referer:   task.Referer,
			UserAgent: task.UserAgent,
			Username:  task.Username,
			Password:  task.Password,
		}, client, m.getSettingsSnapshot())
		cancelProbe()

		if err != nil {
			if ctx.Err() != nil {
				m.handleContextStop(task)
				return
			}
			task.mu.Lock()
			task.Status = StatusError
			task.Error = err.Error()
			task.addLogLocked("error", "Probe failed: "+err.Error())
			task.mu.Unlock()
			return
		}

		task.mu.Lock()
		task.FinalURL = res.FinalURL
		task.TotalSize = res.TotalSize
		task.AcceptRanges = res.AcceptRanges
		task.ContentType = res.ContentType
		if task.FileName == "" || task.FileName == "download.bin" {
			fn, fp := DeduplicatePath(task.SaveDir, res.FileName)
			task.FileName = fn
			task.TargetPath = fp
		}
		task.addLogLocked("info", fmt.Sprintf("Probed: size=%d bytes, acceptRanges=%v, file=%s", res.TotalSize, res.AcceptRanges, task.FileName))
		task.mu.Unlock()
	}

	task.mu.Lock()
	if ctx.Err() != nil {
		task.mu.Unlock()
		m.handleContextStop(task)
		return
	}
	task.Status = StatusDownloading
	task.Error = ""
	task.lastTick = time.Now()
	task.lastBytes = task.Downloaded
	acceptRanges := task.AcceptRanges
	totalSize := task.TotalSize
	targetPath := task.TargetPath
	protocol = task.Protocol
	task.mu.Unlock()

	m.broadcastTask(task)

	partPath := targetPath + ".part"
	usedYTDLP := false

	var dlErr error
	switch protocol {
	case "hls":
		var delegated bool
		delegated, dlErr = m.downloadHLS(ctx, task, client)
		if delegated {
			usedYTDLP = true
		}
	case "dash":
		var delegated bool
		delegated, dlErr = m.downloadDASH(ctx, task, client)
		if delegated {
			usedYTDLP = true
		}
	case "ytdlp":
		usedYTDLP = true
		dlErr = m.downloadYTDLP(ctx, task)
	default:
		if acceptRanges && totalSize > 0 {
			dlErr = m.downloadSegmented(ctx, task, client, partPath, totalSize)
		} else if totalSize == 0 {
			// Empty 0-byte file
			f, err := os.OpenFile(partPath, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0644)
			if err != nil {
				dlErr = err
			} else {
				_ = f.Close()
			}
		} else {
			dlErr = m.downloadSingleStream(ctx, task, client, partPath)
		}
	}

	if dlErr != nil {
		if ctx.Err() != nil {
			m.handleContextStop(task)
			return
		}
		task.mu.Lock()
		task.Status = StatusError
		task.Error = dlErr.Error()
		task.addLogLocked("error", "Download failed: "+dlErr.Error())
		task.mu.Unlock()
		return
	}

	// Double-check if stopped right at the finish line
	if ctx.Err() != nil {
		m.handleContextStop(task)
		return
	}

	// Verify checksum & finalize file
	task.mu.Lock()
	task.Status = StatusVerifying
	task.ActiveConnections = 0
	targetPath = task.TargetPath
	expectedSum := strings.TrimSpace(strings.ToLower(task.ExpectedChecksum))
	algo := strings.TrimSpace(strings.ToLower(task.ChecksumAlgo))
	if algo == "" && expectedSum != "" {
		if len(expectedSum) == 32 {
			algo = "md5"
		} else {
			algo = "sha256"
		}
	}
	task.mu.Unlock()
	m.broadcastTask(task)

	checksumPath := partPath
	if usedYTDLP {
		checksumPath = targetPath
	}

	shaHex, md5Hex, sumErr := computeFileChecksums(checksumPath)
	if sumErr != nil {
		task.mu.Lock()
		task.Status = StatusError
		task.Error = fmt.Sprintf("checksum calculation failed: %v", sumErr)
		task.addLogLocked("error", task.Error)
		task.mu.Unlock()
		return
	}

	task.mu.Lock()
	task.ComputedSHA256 = shaHex
	task.ComputedMD5 = md5Hex
	if expectedSum != "" {
		actual := shaHex
		if algo == "md5" {
			actual = md5Hex
		}
		ok := strings.EqualFold(actual, expectedSum)
		task.ChecksumVerified = &ok
		if !ok {
			task.Status = StatusError
			task.Error = fmt.Sprintf("%s checksum mismatch: expected %s, got %s", strings.ToUpper(algo), expectedSum, actual)
			task.addLogLocked("error", task.Error)
			task.mu.Unlock()
			return
		}
		task.addLogLocked("success", fmt.Sprintf("%s checksum verified: %s", strings.ToUpper(algo), actual))
	}
	task.mu.Unlock()

	// Rename .part to final target path (all file handles are already closed!)
	if !usedYTDLP {
		if err := os.Rename(partPath, targetPath); err != nil {
			task.mu.Lock()
			task.Status = StatusError
			task.Error = fmt.Sprintf("failed to finalize file: %v", err)
			task.addLogLocked("error", task.Error)
			task.mu.Unlock()
			return
		}
	}

	now := time.Now()
	task.mu.Lock()
	if task.TotalSize < 0 {
		task.TotalSize = task.Downloaded
	}
	task.Downloaded = task.TotalSize
	task.Status = StatusCompleted
	task.CompletedAt = &now
	task.Error = ""
	task.SpeedBPS = 0
	task.ETASeconds = 0
	task.addLogLocked("success", fmt.Sprintf("Download completed (%d bytes) -> %s", task.TotalSize, targetPath))
	task.mu.Unlock()
}

func (m *Manager) handleContextStop(task *DownloadTask) {
	task.mu.Lock()
	defer task.mu.Unlock()
	// Keep StatusPaused or StatusCanceled if caller already set it; otherwise default to StatusPaused.
	if task.Status != StatusCanceled && task.Status != StatusPaused && task.Status != StatusQueued {
		task.Status = StatusPaused
	}
	for _, seg := range task.Segments {
		if seg.State == "downloading" || seg.State == "connecting" {
			if task.Status == StatusCanceled {
				seg.State = "paused"
			} else {
				seg.State = "paused"
			}
			seg.SpeedBPS = 0
		}
	}
	if task.Status == StatusPaused {
		task.addLogLocked("info", fmt.Sprintf("Paused at %d bytes", task.Downloaded))
	} else if task.Status == StatusCanceled {
		task.addLogLocked("warn", "Download canceled by user")
	}
}

func (m *Manager) downloadSingleStream(ctx context.Context, task *DownloadTask, client *http.Client, partPath string) error {
	task.mu.Lock()
	task.Segments = []*Segment{{
		ID:       1,
		Start:    0,
		Current:  0,
		End:      task.TotalSize,
		State:    "connecting",
		lastTime: time.Now(),
	}}
	task.Downloaded = 0
	task.ActiveConnections = 1
	seg := task.Segments[0]
	task.addLogLocked("info", "Server does not support byte ranges; downloading on 1 sequential connection")
	task.mu.Unlock()

	f, err := os.OpenFile(partPath, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}
	defer f.Close()

	reqURL := task.FinalURL
	if reqURL == "" {
		reqURL = task.URL
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return err
	}
	applyRequestHeaders(httpReq, task.Headers, task.Cookies, task.Referer, task.UserAgent, task.Username, task.Password, m.getDefaultUserAgent())

	resp, err := client.Do(httpReq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		return fmt.Errorf("HTTP %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	}

	task.mu.Lock()
	if task.TotalSize < 0 && resp.ContentLength > 0 {
		task.TotalSize = resp.ContentLength
		seg.End = resp.ContentLength
	}
	seg.State = "downloading"
	task.mu.Unlock()

	buf := make([]byte, readChunk)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if err := m.globalLimiter.WaitN(ctx, n); err != nil {
				return err
			}
			if err := task.limiter.WaitN(ctx, n); err != nil {
				return err
			}
			if _, werr := f.Write(buf[:n]); werr != nil {
				return werr
			}
			task.mu.Lock()
			seg.Current += int64(n)
			task.Downloaded += int64(n)
			task.mu.Unlock()
		}
		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			return readErr
		}
	}

	if err := f.Sync(); err != nil {
		return err
	}

	task.mu.Lock()
	seg.State = "completed"
	seg.SpeedBPS = 0
	if seg.End <= 0 {
		seg.End = seg.Current
	}
	task.mu.Unlock()
	return nil
}

func (m *Manager) downloadSegmented(ctx context.Context, task *DownloadTask, client *http.Client, partPath string, totalSize int64) error {
	task.mu.Lock()
	if len(task.Segments) == 0 {
		numSegs := task.MaxConnections
		maxBySize := int(totalSize / MinSplitSize)
		if maxBySize < 1 {
			maxBySize = 1
		}
		if numSegs > maxBySize {
			numSegs = maxBySize
		}
		if numSegs < 1 {
			numSegs = 1
		}
		chunk := totalSize / int64(numSegs)
		task.Segments = make([]*Segment, 0, numSegs)
		var offset int64
		for i := 0; i < numSegs; i++ {
			end := offset + chunk
			if i == numSegs-1 {
				end = totalSize
			}
			task.Segments = append(task.Segments, &Segment{
				ID:       i + 1,
				Start:    offset,
				Current:  offset,
				End:      end,
				State:    "pending",
				lastTime: time.Now(),
			})
			offset = end
		}
		task.addLogLocked("info", fmt.Sprintf("Initialized %d dynamic segments for %d bytes", numSegs, totalSize))
	} else {
		var resumedBytes int64
		for _, seg := range task.Segments {
			if seg.Current < seg.Start {
				seg.Current = seg.Start
			}
			if seg.Current > seg.End {
				seg.Current = seg.End
			}
			resumedBytes += seg.Current - seg.Start
			if seg.Current >= seg.End {
				seg.State = "completed"
				seg.SpeedBPS = 0
			} else {
				seg.State = "pending"
				seg.SpeedBPS = 0
				seg.Error = ""
				seg.lastBytes = seg.Current
				seg.lastTime = time.Now()
			}
		}
		task.Downloaded = resumedBytes
		task.addLogLocked("info", fmt.Sprintf("Resuming segmented download from %d / %d bytes", resumedBytes, totalSize))
	}
	workers := task.MaxConnections
	if workers < 1 {
		workers = 1
	}
	task.mu.Unlock()

	partFile, err := os.OpenFile(partPath, os.O_CREATE|os.O_RDWR, 0644)
	if err != nil {
		return err
	}
	// Ensure exact close BEFORE return so Windows os.Rename never hits file lock!
	closed := false
	closePart := func() {
		if !closed {
			closed = true
			_ = partFile.Sync()
			_ = partFile.Close()
		}
	}
	defer closePart()

	if info, statErr := partFile.Stat(); statErr == nil && info.Size() != totalSize {
		if err := partFile.Truncate(totalSize); err != nil {
			return err
		}
	}

	dlCtx, cancelWorkers := context.WithCancel(ctx)
	defer cancelWorkers()

	var (
		wg       sync.WaitGroup
		errMu    sync.Mutex
		firstErr error
	)
	recordErr := func(e error) {
		if e == nil || errors.Is(e, context.Canceled) {
			return
		}
		errMu.Lock()
		if firstErr == nil {
			firstErr = e
		}
		errMu.Unlock()
		cancelWorkers()
	}

	for w := 1; w <= workers; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			buf := make([]byte, readChunk)

			for {
				if dlCtx.Err() != nil {
					return
				}

				task.mu.Lock()
				seg := acquireSegmentLocked(task, workerID)
				if seg == nil {
					task.mu.Unlock()
					return
				}
				task.ActiveConnections++
				task.mu.Unlock()

				segErr := m.runSegmentWorker(dlCtx, task, seg, client, partFile, buf)

				task.mu.Lock()
				if task.ActiveConnections > 0 {
					task.ActiveConnections--
				}
				task.mu.Unlock()

				if segErr != nil {
					recordErr(segErr)
					return
				}
			}
		}(w)
	}

	wg.Wait()
	closePart()

	if firstErr != nil {
		return firstErr
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}

	// Verify all segments completed cleanly
	task.mu.Lock()
	var completedTotal int64
	for _, seg := range task.Segments {
		if seg.Current < seg.End {
			task.mu.Unlock()
			return fmt.Errorf("segment #%d incomplete (%d < %d)", seg.ID, seg.Current, seg.End)
		}
		completedTotal += seg.Current - seg.Start
	}
	task.Downloaded = completedTotal
	task.mu.Unlock()

	return nil
}

func acquireSegmentLocked(task *DownloadTask, workerID int) *Segment {
	// 1. Prefer any pending segment
	for _, s := range task.Segments {
		if s.State == "pending" && s.Current < s.End {
			s.State = "connecting"
			s.Error = ""
			s.lastBytes = s.Current
			s.lastTime = time.Now()
			return s
		}
	}

	// 2. Work-stealing: split largest active segment in half if remaining >= 2 * MinSplitSize
	var best *Segment
	var bestRem int64
	for _, s := range task.Segments {
		if (s.State == "downloading" || s.State == "connecting") && s.Current < s.End {
			rem := s.End - s.Current
			if rem > bestRem {
				bestRem = rem
				best = s
			}
		}
	}
	if best != nil && bestRem >= 2*MinSplitSize {
		mid := best.Current + bestRem/2
		oldEnd := best.End
		best.End = mid
		newSeg := &Segment{
			ID:        len(task.Segments) + 1,
			Start:     mid,
			Current:   mid,
			End:       oldEnd,
			State:     "connecting",
			lastBytes: mid,
			lastTime:  time.Now(),
		}
		task.Segments = append(task.Segments, newSeg)
		task.addLogLocked("info", fmt.Sprintf("Dynamic split: connection #%d split segment #%d at byte %d (%d bytes)", workerID, best.ID, mid, oldEnd-mid))
		return newSeg
	}

	return nil
}

func (m *Manager) runSegmentWorker(ctx context.Context, task *DownloadTask, seg *Segment, client *http.Client, partFile *os.File, buf []byte) error {
	var lastErr error
	for attempt := 0; attempt <= maxSegRetry; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		if attempt > 0 {
			backoff := time.Duration(500*(1<<uint(attempt-1))) * time.Millisecond
			if backoff > 8*time.Second {
				backoff = 8 * time.Second
			}
			task.AddLog("warn", fmt.Sprintf("Segment #%d retrying (%d/%d) after %v: %v", seg.ID, attempt, maxSegRetry, backoff, lastErr))
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}

		task.mu.Lock()
		startByte := seg.Current
		endByte := seg.End
		if startByte >= endByte {
			seg.State = "completed"
			seg.SpeedBPS = 0
			task.mu.Unlock()
			return nil
		}
		reqURL := task.FinalURL
		if reqURL == "" {
			reqURL = task.URL
		}
		headers := task.Headers
		cookies := task.Cookies
		referer := task.Referer
		ua := task.UserAgent
		user := task.Username
		pass := task.Password
		seg.State = "connecting"
		task.mu.Unlock()

		httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
		if err != nil {
			return err
		}
		applyRequestHeaders(httpReq, headers, cookies, referer, ua, user, pass, m.getDefaultUserAgent())
		httpReq.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", startByte, endByte-1))

		resp, err := client.Do(httpReq)
		if err != nil {
			lastErr = err
			continue
		}

		if resp.StatusCode == http.StatusOK {
			_ = resp.Body.Close()
			if startByte > 0 {
				// CRITICAL SAFETY CHECK: never write byte 0 at non-zero offset!
				task.mu.Lock()
				seg.State = "error"
				seg.Error = errRangeIgnored.Error()
				task.mu.Unlock()
				return errRangeIgnored
			}
			// If startByte == 0 and server unexpectedly stopped honoring ranges, also fail cleanly if multi-segment
			task.mu.Lock()
			multiSeg := len(task.Segments) > 1
			task.mu.Unlock()
			if multiSeg {
				task.mu.Lock()
				seg.State = "error"
				seg.Error = errRangeIgnored.Error()
				task.mu.Unlock()
				return errRangeIgnored
			}
		} else if resp.StatusCode != http.StatusPartialContent {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
				errMsg := fmt.Sprintf("HTTP %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
				task.mu.Lock()
				seg.State = "error"
				seg.Error = errMsg
				task.mu.Unlock()
				return errors.New(errMsg)
			}
			lastErr = fmt.Errorf("HTTP %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
			continue
		}

		task.mu.Lock()
		seg.State = "downloading"
		task.mu.Unlock()

		segDone, streamErr := m.streamSegmentBody(ctx, task, seg, resp.Body, partFile, buf)
		_ = resp.Body.Close()

		if segDone {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		lastErr = streamErr
	}

	task.mu.Lock()
	seg.State = "error"
	if lastErr != nil {
		seg.Error = lastErr.Error()
	}
	task.mu.Unlock()
	if lastErr == nil {
		lastErr = errors.New("segment failed after retries")
	}
	return lastErr
}

func (m *Manager) streamSegmentBody(ctx context.Context, task *DownloadTask, seg *Segment, body io.Reader, partFile *os.File, buf []byte) (bool, error) {
	for {
		// Check if another worker already split and finished this segment range
		task.mu.Lock()
		if seg.Current >= seg.End {
			seg.State = "completed"
			seg.SpeedBPS = 0
			task.mu.Unlock()
			return true, nil
		}
		task.mu.Unlock()

		n, readErr := body.Read(buf)
		if n > 0 {
			if err := m.globalLimiter.WaitN(ctx, n); err != nil {
				return false, err
			}
			if err := task.limiter.WaitN(ctx, n); err != nil {
				return false, err
			}

			task.mu.Lock()
			remaining := seg.End - seg.Current
			if remaining <= 0 {
				seg.State = "completed"
				seg.SpeedBPS = 0
				task.mu.Unlock()
				return true, nil
			}
			writeLen := int64(n)
			if writeLen > remaining {
				writeLen = remaining
			}
			offset := seg.Current
			seg.Current += writeLen
			task.Downloaded += writeLen
			reachedEnd := seg.Current >= seg.End
			if reachedEnd {
				seg.State = "completed"
				seg.SpeedBPS = 0
			}
			task.mu.Unlock()

			if _, werr := partFile.WriteAt(buf[:writeLen], offset); werr != nil {
				return false, werr
			}

			if reachedEnd || writeLen < int64(n) {
				return true, nil
			}
		}

		if readErr != nil {
			if readErr == io.EOF {
				task.mu.Lock()
				done := seg.Current >= seg.End
				if done {
					seg.State = "completed"
					seg.SpeedBPS = 0
				}
				task.mu.Unlock()
				if done {
					return true, nil
				}
				return false, io.ErrUnexpectedEOF
			}
			return false, readErr
		}
	}
}

func computeFileChecksums(path string) (string, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", "", err
	}
	defer f.Close()

	hSha := sha256.New()
	hMd5 := md5.New()
	if _, err := io.Copy(io.MultiWriter(hSha, hMd5), f); err != nil {
		return "", "", err
	}
	return hex.EncodeToString(hSha.Sum(nil)), hex.EncodeToString(hMd5.Sum(nil)), nil
}
