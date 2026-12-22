package engine

import (
	"bufio"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// HLSVariant describes one stream entry in an HLS Master Playlist.
type HLSVariant struct {
	URL       string
	Bandwidth int64
	Width     int
	Height    int
	FrameRate float64
	Codecs    string
	AudioGrp  string
}

// HLSSegment describes one downloadable chunk in an HLS Media Playlist.
type HLSSegment struct {
	Index      int
	URL        string
	Duration   float64
	ByteRange  string // "bytes=start-end" if set
	KeyMethod  string // "", "NONE", "AES-128", "SAMPLE-AES"
	KeyURI     string
	KeyIV      string
	MediaSeq   uint64
}

// HLSInitMap describes an #EXT-X-MAP initialization segment (fMP4).
type HLSInitMap struct {
	URL       string
	ByteRange string
	KeyMethod string
	KeyURI    string
	KeyIV     string
}

// HLSProbeInfo represents parsed metadata from either a Master or Media HLS playlist.
type HLSProbeInfo struct {
	URL              string
	IsMaster         bool
	HasSeparateAudio bool
	Variants         []HLSVariant
	MediaSegments    []HLSSegment
	InitMap          *HLSInitMap
	TotalDuration    float64
	Encryption       string
	SuggestedName    string
	Formats          []VideoFormatOption
}

var attrRe = regexp.MustCompile(`([A-Z0-9-]+)=("[^"]*"|[^,]*)`)

func parseHLSAttributes(line string) map[string]string {
	out := make(map[string]string)
	for _, m := range attrRe.FindAllStringSubmatch(line, -1) {
		k := m[1]
		v := strings.Trim(m[2], `"`)
		out[k] = v
	}
	return out
}

func resolveHLSURL(base *url.URL, ref string) (string, error) {
	u, err := base.Parse(strings.TrimSpace(ref))
	if err != nil {
		return "", err
	}
	return u.String(), nil
}

func formatByteRangeHeader(spec string, prevEnd int64) (header string, nextEnd int64, err error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return "", prevEnd, nil
	}
	parts := strings.SplitN(spec, "@", 2)
	length, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || length <= 0 {
		return "", prevEnd, fmt.Errorf("invalid BYTERANGE length %q", spec)
	}
	offset := prevEnd
	if len(parts) == 2 {
		offset, err = strconv.ParseInt(parts[1], 10, 64)
		if err != nil || offset < 0 {
			return "", prevEnd, fmt.Errorf("invalid BYTERANGE offset %q", spec)
		}
	}
	end := offset + length - 1
	return fmt.Sprintf("bytes=%d-%d", offset, end), end + 1, nil
}

func fetchPlaylistText(ctx context.Context, rawURL string, headers map[string]string, cookies, referer, ua, user, pass, fallbackUA string, client *http.Client) (string, *url.URL, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", nil, err
	}
	applyRequestHeaders(req, headers, cookies, referer, ua, user, pass, fallbackUA)
	resp, err := client.Do(req)
	if err != nil {
		return "", nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return "", nil, fmt.Errorf("HTTP %d %s fetching playlist", resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
	if err != nil {
		return "", nil, err
	}
	baseURL := req.URL
	if resp.Request != nil && resp.Request.URL != nil {
		baseURL = resp.Request.URL
	}
	return string(data), baseURL, nil
}

// ParseHLSPlaylist parses either a Master or Media M3U8 playlist against baseURL.
func ParseHLSPlaylist(content string, baseURL *url.URL) (*HLSProbeInfo, error) {
	info := &HLSProbeInfo{
		URL: baseURL.String(),
	}

	scanner := bufio.NewScanner(strings.NewReader(content))
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	var (
		hasHeader       bool
		pendingVariant  *HLSVariant
		pendingDur      float64
		pendingRange    string
		curKeyMethod    string
		curKeyURI       string
		curKeyIV        string
		mediaSeq        uint64
		segIdx          int
		prevSegByteEnd  int64
		prevMapByteEnd  int64
	)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#EXTM3U") {
			hasHeader = true
			continue
		}
		if strings.HasPrefix(line, "#EXT-X-MEDIA:") {
			attrs := parseHLSAttributes(strings.TrimPrefix(line, "#EXT-X-MEDIA:"))
			if strings.EqualFold(attrs["TYPE"], "AUDIO") && attrs["URI"] != "" {
				info.HasSeparateAudio = true
			}
			continue
		}
		if strings.HasPrefix(line, "#EXT-X-STREAM-INF:") {
			info.IsMaster = true
			attrs := parseHLSAttributes(strings.TrimPrefix(line, "#EXT-X-STREAM-INF:"))
			v := &HLSVariant{
				Codecs:   attrs["CODECS"],
				AudioGrp: attrs["AUDIO"],
			}
			if bw, err := strconv.ParseInt(attrs["BANDWIDTH"], 10, 64); err == nil {
				v.Bandwidth = bw
			}
			if res := attrs["RESOLUTION"]; res != "" {
				if wh := strings.SplitN(res, "x", 2); len(wh) == 2 {
					v.Width, _ = strconv.Atoi(wh[0])
					v.Height, _ = strconv.Atoi(wh[1])
				}
			}
			if fps, err := strconv.ParseFloat(attrs["FRAME-RATE"], 64); err == nil {
				v.FrameRate = fps
			}
			pendingVariant = v
			continue
		}
		if strings.HasPrefix(line, "#EXT-X-MEDIA-SEQUENCE:") {
			val := strings.TrimSpace(strings.TrimPrefix(line, "#EXT-X-MEDIA-SEQUENCE:"))
			if seq, err := strconv.ParseUint(val, 10, 64); err == nil {
				mediaSeq = seq
			}
			continue
		}
		if strings.HasPrefix(line, "#EXT-X-KEY:") {
			attrs := parseHLSAttributes(strings.TrimPrefix(line, "#EXT-X-KEY:"))
			method := strings.ToUpper(attrs["METHOD"])
			if method == "" || method == "NONE" {
				curKeyMethod = ""
				curKeyURI = ""
				curKeyIV = ""
			} else {
				curKeyMethod = method
				if uri := attrs["URI"]; uri != "" {
					if abs, err := resolveHLSURL(baseURL, uri); err == nil {
						curKeyURI = abs
					}
				}
				curKeyIV = attrs["IV"]
				if info.Encryption == "" {
					info.Encryption = method
				}
			}
			continue
		}
		if strings.HasPrefix(line, "#EXT-X-MAP:") {
			attrs := parseHLSAttributes(strings.TrimPrefix(line, "#EXT-X-MAP:"))
			if uri := attrs["URI"]; uri != "" {
				abs, err := resolveHLSURL(baseURL, uri)
				if err == nil {
					brHdr := ""
					if br := attrs["BYTERANGE"]; br != "" {
						if h, next, err := formatByteRangeHeader(br, prevMapByteEnd); err == nil {
							brHdr = h
							prevMapByteEnd = next
						}
					}
					info.InitMap = &HLSInitMap{
						URL:       abs,
						ByteRange: brHdr,
						KeyMethod: curKeyMethod,
						KeyURI:    curKeyURI,
						KeyIV:     curKeyIV,
					}
				}
			}
			continue
		}
		if strings.HasPrefix(line, "#EXT-X-BYTERANGE:") {
			br := strings.TrimSpace(strings.TrimPrefix(line, "#EXT-X-BYTERANGE:"))
			if h, next, err := formatByteRangeHeader(br, prevSegByteEnd); err == nil {
				pendingRange = h
				prevSegByteEnd = next
			}
			continue
		}
		if strings.HasPrefix(line, "#EXTINF:") {
			val := strings.TrimPrefix(line, "#EXTINF:")
			if comma := strings.Index(val, ","); comma >= 0 {
				val = val[:comma]
			}
			pendingDur, _ = strconv.ParseFloat(strings.TrimSpace(val), 64)
			continue
		}
		if strings.HasPrefix(line, "#") {
			continue
		}

		// Non-comment URI line
		abs, err := resolveHLSURL(baseURL, line)
		if err != nil {
			continue
		}
		if pendingVariant != nil {
			pendingVariant.URL = abs
			info.Variants = append(info.Variants, *pendingVariant)
			pendingVariant = nil
		} else {
			info.MediaSegments = append(info.MediaSegments, HLSSegment{
				Index:     segIdx,
				URL:       abs,
				Duration:  pendingDur,
				ByteRange: pendingRange,
				KeyMethod: curKeyMethod,
				KeyURI:    curKeyURI,
				KeyIV:     curKeyIV,
				MediaSeq:  mediaSeq + uint64(segIdx),
			})
			info.TotalDuration += pendingDur
			segIdx++
			pendingDur = 0
			pendingRange = ""
		}
	}

	if !hasHeader && len(info.Variants) == 0 && len(info.MediaSegments) == 0 {
		return nil, errors.New("not a valid HLS (#EXTM3U) playlist")
	}

	// Build quality options list
	if info.IsMaster && len(info.Variants) > 0 {
		sort.SliceStable(info.Variants, func(i, j int) bool {
			if info.Variants[i].Height != info.Variants[j].Height {
				return info.Variants[i].Height > info.Variants[j].Height
			}
			return info.Variants[i].Bandwidth > info.Variants[j].Bandwidth
		})
		proto := "hls"
		if info.HasSeparateAudio {
			proto = "ytdlp"
		}
		info.Formats = make([]VideoFormatOption, 0, len(info.Variants))
		for _, v := range info.Variants {
			label := "HLS Stream"
			id := v.URL
			if info.HasSeparateAudio && v.Height > 0 {
				id = fmt.Sprintf("height:%d", v.Height)
			}
			if v.Height > 0 {
				label = fmt.Sprintf("%dp (HLS • %dx%d", v.Height, v.Width, v.Height)
				if v.Bandwidth > 0 {
					label += fmt.Sprintf(" • %.1f Mbps", float64(v.Bandwidth)/1_000_000.0)
				}
				label += ")"
			} else if v.Bandwidth > 0 {
				label = fmt.Sprintf("HLS • %.1f Mbps", float64(v.Bandwidth)/1_000_000.0)
			}
			info.Formats = append(info.Formats, VideoFormatOption{
				ID:         id,
				Label:      label,
				Protocol:   proto,
				Ext:        "mp4",
				Height:     v.Height,
				FPS:        v.FrameRate,
				VariantURL: v.URL,
			})
		}
	} else {
		label := "Best Available Quality (HLS Stream)"
		if len(info.MediaSegments) > 0 {
			label = fmt.Sprintf("HLS Stream (%d segments • MP4)", len(info.MediaSegments))
		}
		info.Formats = []VideoFormatOption{{
			ID:       "best",
			Label:    label,
			Protocol: "hls",
			Ext:      "mp4",
		}}
	}

	rawBase := extractFilename("", baseURL.String(), "")
	ext := filepath.Ext(rawBase)
	stem := strings.TrimSuffix(rawBase, ext)
	if stem == "" || stem == "download" || stem == "index" || stem == "master" || stem == "playlist" {
		stem = "hls-video"
	}
	info.SuggestedName = SanitizeWindowsFilename(stem + ".mp4")
	return info, nil
}

// ProbeHLS fetches and parses an HLS playlist URL.
func ProbeHLS(ctx context.Context, rawURL string, req ProbeRequest, client *http.Client, settings Settings) (*HLSProbeInfo, error) {
	body, baseURL, err := fetchPlaylistText(ctx, rawURL, req.Headers, req.Cookies, req.Referer, req.UserAgent, req.Username, req.Password, settings.DefaultUserAgent, client)
	if err != nil {
		return nil, err
	}
	return ParseHLSPlaylist(body, baseURL)
}

func decodeIV(ivHex string, mediaSeq uint64) ([]byte, error) {
	iv := make([]byte, aes.BlockSize)
	ivHex = strings.TrimSpace(ivHex)
	if ivHex == "" {
		binary.BigEndian.PutUint64(iv[8:], mediaSeq)
		return iv, nil
	}
	ivHex = strings.TrimPrefix(strings.ToLower(ivHex), "0x")
	if len(ivHex)%2 == 1 {
		ivHex = "0" + ivHex
	}
	decoded, err := hex.DecodeString(ivHex)
	if err != nil {
		return nil, fmt.Errorf("invalid AES-128 IV %q: %w", ivHex, err)
	}
	if len(decoded) > aes.BlockSize {
		decoded = decoded[len(decoded)-aes.BlockSize:]
	}
	copy(iv[aes.BlockSize-len(decoded):], decoded)
	return iv, nil
}

func decryptAES128CBC(ciphertext, key, iv []byte) ([]byte, error) {
	if len(ciphertext) == 0 {
		return ciphertext, nil
	}
	if len(ciphertext)%aes.BlockSize != 0 {
		return nil, errors.New("AES-128 segment size is not a multiple of block size")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	out := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(out, ciphertext)
	// Strip valid PKCS#7 padding
	pad := int(out[len(out)-1])
	if pad >= 1 && pad <= aes.BlockSize && pad <= len(out) {
		valid := true
		for i := len(out) - pad; i < len(out); i++ {
			if int(out[i]) != pad {
				valid = false
				break
			}
		}
		if valid {
			out = out[:len(out)-pad]
		}
	}
	return out, nil
}

// downloadHLS downloads an HLS playlist concurrently with pause/resume support, optional AES-128 decryption,
// and lossless ffmpeg MP4 remuxing. Returns delegated=true if redirected to yt-dlp for separate audio merging.
func (m *Manager) downloadHLS(ctx context.Context, task *DownloadTask, client *http.Client) (delegated bool, err error) {
	task.mu.Lock()
	targetPlaylistURL := task.URL
	formatID := strings.TrimSpace(task.FormatID)
	headers := task.Headers
	cookies := task.Cookies
	referer := task.Referer
	ua := task.UserAgent
	user := task.Username
	pass := task.Password
	targetPath := task.TargetPath
	maxConns := task.MaxConnections
	task.mu.Unlock()

	if strings.HasPrefix(formatID, "http://") || strings.HasPrefix(formatID, "https://") {
		targetPlaylistURL = formatID
	}

	task.AddLog("info", "Fetching HLS playlist: "+targetPlaylistURL)
	body, baseURL, err := fetchPlaylistText(ctx, targetPlaylistURL, headers, cookies, referer, ua, user, pass, m.getDefaultUserAgent(), client)
	if err != nil {
		return false, err
	}
	info, err := ParseHLSPlaylist(body, baseURL)
	if err != nil {
		return false, err
	}

	if info.IsMaster {
		if info.HasSeparateAudio {
			task.AddLog("info", "HLS master playlist has separate audio renditions; delegating merge to video extractor...")
			task.mu.Lock()
			task.Protocol = "ytdlp"
			task.mu.Unlock()
			return true, m.downloadYTDLP(ctx, task)
		}
		if len(info.Variants) == 0 {
			return false, errors.New("HLS master playlist contains no playable variants")
		}
		chosen := info.Variants[0]
		if strings.HasPrefix(formatID, "height:") {
			if wantH, perr := strconv.Atoi(strings.TrimPrefix(formatID, "height:")); perr == nil {
				for _, v := range info.Variants {
					if v.Height <= wantH && v.Height > 0 {
						chosen = v
						break
					}
				}
			}
		}
		task.AddLog("info", fmt.Sprintf("Selected HLS variant: %dx%d (%s)", chosen.Width, chosen.Height, chosen.URL))
		body2, baseURL2, err := fetchPlaylistText(ctx, chosen.URL, headers, cookies, referer, ua, user, pass, m.getDefaultUserAgent(), client)
		if err != nil {
			return false, err
		}
		info, err = ParseHLSPlaylist(body2, baseURL2)
		if err != nil {
			return false, err
		}
	}

	if len(info.MediaSegments) == 0 {
		return false, errors.New("HLS media playlist contains no segments")
	}
	if strings.EqualFold(info.Encryption, "SAMPLE-AES") || strings.EqualFold(info.Encryption, "SAMPLE-AES-CTR") {
		return false, errors.New("stream uses DRM (SAMPLE-AES) encryption and cannot be decrypted")
	}

	segDir := targetPath + ".hls"
	if err := os.MkdirAll(segDir, 0755); err != nil {
		return false, err
	}

	var keyMu sync.Mutex
	keyCache := make(map[string][]byte)
	fetchKey := func(kURI string) ([]byte, error) {
		keyMu.Lock()
		if k, ok := keyCache[kURI]; ok {
			keyMu.Unlock()
			return k, nil
		}
		keyMu.Unlock()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, kURI, nil)
		if err != nil {
			return nil, err
		}
		applyRequestHeaders(req, headers, cookies, referer, ua, user, pass, m.getDefaultUserAgent())
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 400 {
			return nil, fmt.Errorf("HTTP %d fetching AES-128 key", resp.StatusCode)
		}
		key, err := io.ReadAll(io.LimitReader(resp.Body, 1024))
		if err != nil {
			return nil, err
		}
		if len(key) != 16 {
			return nil, fmt.Errorf("expected 16-byte AES-128 key, got %d bytes", len(key))
		}
		keyMu.Lock()
		keyCache[kURI] = key
		keyMu.Unlock()
		return key, nil
	}

	downloadOne := func(rawURL, byteRange, keyMethod, keyURI, keyIV string, mediaSeq uint64, dest string) (int64, error) {
		var lastErr error
		for attempt := 0; attempt <= 4; attempt++ {
			if ctx.Err() != nil {
				return 0, ctx.Err()
			}
			if attempt > 0 {
				t := time.NewTimer(time.Duration(400*(1<<uint(attempt-1))) * time.Millisecond)
				select {
				case <-ctx.Done():
					t.Stop()
					return 0, ctx.Err()
				case <-t.C:
				}
			}

			req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
			if err != nil {
				return 0, err
			}
			applyRequestHeaders(req, headers, cookies, referer, ua, user, pass, m.getDefaultUserAgent())
			if byteRange != "" {
				req.Header.Set("Range", byteRange)
			}

			resp, err := client.Do(req)
			if err != nil {
				lastErr = err
				continue
			}
			if resp.StatusCode >= 400 {
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotFound {
					return 0, fmt.Errorf("HTTP %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
				}
				lastErr = fmt.Errorf("HTTP %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
				continue
			}

			// Stream body into memory respecting limiters (HLS segments are typically 100KB-4MB)
			var data []byte
			buf := make([]byte, readChunk)
			var readErr error
			for {
				n, rerr := resp.Body.Read(buf)
				if n > 0 {
					if err := m.globalLimiter.WaitN(ctx, n); err != nil {
						_ = resp.Body.Close()
						return 0, err
					}
					if err := task.limiter.WaitN(ctx, n); err != nil {
						_ = resp.Body.Close()
						return 0, err
					}
					data = append(data, buf[:n]...)
				}
				if rerr != nil {
					if rerr != io.EOF {
						readErr = rerr
					}
					break
				}
			}
			_ = resp.Body.Close()
			if readErr != nil {
				lastErr = readErr
				continue
			}

			if strings.EqualFold(keyMethod, "AES-128") {
				key, err := fetchKey(keyURI)
				if err != nil {
					return 0, err
				}
				iv, err := decodeIV(keyIV, mediaSeq)
				if err != nil {
					return 0, err
				}
				data, err = decryptAES128CBC(data, key, iv)
				if err != nil {
					return 0, err
				}
			}

			tmp := dest + ".tmp"
			f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
			if err != nil {
				return 0, err
			}
			if _, err := f.Write(data); err != nil {
				_ = f.Close()
				_ = os.Remove(tmp)
				return 0, err
			}
			if err := f.Close(); err != nil {
				_ = os.Remove(tmp)
				return 0, err
			}
			if err := os.Rename(tmp, dest); err != nil {
				_ = os.Remove(tmp)
				return 0, err
			}
			return int64(len(data)), nil
		}
		return 0, lastErr
	}

	// Optional fMP4 init segment
	var initFile string
	if info.InitMap != nil {
		initFile = filepath.Join(segDir, "init.bin")
		if st, err := os.Stat(initFile); err != nil || st.Size() == 0 {
			if _, err := downloadOne(info.InitMap.URL, info.InitMap.ByteRange, info.InitMap.KeyMethod, info.InitMap.KeyURI, info.InitMap.KeyIV, 0, initFile); err != nil {
				return false, fmt.Errorf("failed to download HLS init map: %w", err)
			}
		}
	}

	totalSegs := len(info.MediaSegments)
	displayBuckets := totalSegs
	if displayBuckets > 32 {
		displayBuckets = 32
	}
	bucketCounts := make([]int, displayBuckets)
	bucketTotals := make([]int, displayBuckets)
	for i := 0; i < totalSegs; i++ {
		b := (i * displayBuckets) / totalSegs
		bucketTotals[b]++
	}

	task.mu.Lock()
	task.DurationSec = info.TotalDuration
	task.AcceptRanges = true
	task.Segments = make([]*Segment, displayBuckets)
	for b := 0; b < displayBuckets; b++ {
		task.Segments[b] = &Segment{
			ID:       b + 1,
			Start:    int64(b),
			Current:  int64(b),
			End:      int64(b + 1),
			State:    "pending",
			lastTime: time.Now(),
		}
	}
	task.Downloaded = 0
	task.TotalSize = -1
	task.addLogLocked("info", fmt.Sprintf("Downloading %d HLS segments (encryption=%s, duration=%.1fs)", totalSegs, info.Encryption, info.TotalDuration))
	task.mu.Unlock()

	workers := maxConns
	if workers < 1 {
		workers = 4
	}
	if workers > 16 {
		workers = 16
	}
	if workers > totalSegs {
		workers = totalSegs
	}

	workCh := make(chan HLSSegment, totalSegs)
	for _, s := range info.MediaSegments {
		workCh <- s
	}
	close(workCh)

	var (
		completedCount atomic.Int64
		dlCtx, cancel  = context.WithCancel(ctx)
		wg             sync.WaitGroup
		errMu          sync.Mutex
		firstErr       error
	)
	defer cancel()

	recordErr := func(e error) {
		if e == nil || errors.Is(e, context.Canceled) {
			return
		}
		errMu.Lock()
		if firstErr == nil {
			firstErr = e
		}
		errMu.Unlock()
		cancel()
	}

	var bucketMu sync.Mutex
	markBucket := func(segIndex int, bytesAdded int64, active bool) {
		b := (segIndex * displayBuckets) / totalSegs
		bucketMu.Lock()
		if !active {
			bucketCounts[b]++
		}
		cnt := bucketCounts[b]
		tot := bucketTotals[b]
		bucketMu.Unlock()

		task.mu.Lock()
		if b < len(task.Segments) {
			s := task.Segments[b]
			if active {
				s.State = "downloading"
			} else if cnt >= tot {
				s.State = "completed"
				s.Current = s.End
			} else {
				s.State = "downloading"
			}
		}
		if bytesAdded > 0 {
			task.Downloaded += bytesAdded
			doneNow := completedCount.Load()
			if doneNow > 0 {
				avg := task.Downloaded / doneNow
				task.TotalSize = avg * int64(totalSegs)
			}
		}
		task.mu.Unlock()
	}

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for seg := range workCh {
				if dlCtx.Err() != nil {
					return
				}
				dest := filepath.Join(segDir, fmt.Sprintf("seg_%06d.bin", seg.Index))
				if st, serr := os.Stat(dest); serr == nil && st.Size() > 0 {
					completedCount.Add(1)
					markBucket(seg.Index, st.Size(), false)
					continue
				}

				task.mu.Lock()
				task.ActiveConnections++
				task.mu.Unlock()
				markBucket(seg.Index, 0, true)

				nBytes, derr := downloadOne(seg.URL, seg.ByteRange, seg.KeyMethod, seg.KeyURI, seg.KeyIV, seg.MediaSeq, dest)

				task.mu.Lock()
				if task.ActiveConnections > 0 {
					task.ActiveConnections--
				}
				task.mu.Unlock()

				if derr != nil {
					recordErr(derr)
					return
				}
				completedCount.Add(1)
				markBucket(seg.Index, nBytes, false)
			}
		}()
	}

	wg.Wait()
	if firstErr != nil {
		return false, firstErr
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}

	// Merge segments sequentially into <TargetPath>.part
	task.mu.Lock()
	task.Status = StatusMerging
	task.ActiveConnections = 0
	task.addLogLocked("info", fmt.Sprintf("Merging %d HLS segments into output file...", totalSegs))
	task.mu.Unlock()
	m.broadcastTask(task)

	partPath := targetPath + ".part"
	outFile, err := os.OpenFile(partPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return false, err
	}

	var firstByte byte
	var haveFirstByte bool
	var totalWritten int64

	appendFile := func(src string) error {
		in, err := os.Open(src)
		if err != nil {
			return err
		}
		defer in.Close()
		if !haveFirstByte {
			var b1 [1]byte
			if n, _ := in.Read(b1[:]); n == 1 {
				firstByte = b1[0]
				haveFirstByte = true
				if _, err := outFile.Write(b1[:]); err != nil {
					return err
				}
				totalWritten++
			}
		}
		n, err := io.Copy(outFile, in)
		totalWritten += n
		return err
	}

	if initFile != "" {
		if err := appendFile(initFile); err != nil {
			_ = outFile.Close()
			return false, err
		}
	}
	for i := 0; i < totalSegs; i++ {
		segFile := filepath.Join(segDir, fmt.Sprintf("seg_%06d.bin", i))
		if err := appendFile(segFile); err != nil {
			_ = outFile.Close()
			return false, err
		}
	}
	_ = outFile.Sync()
	if err := outFile.Close(); err != nil {
		return false, err
	}

	// Optional lossless MPEG-TS -> MP4 remux using ffmpeg when first byte is TS sync (0x47)
	if haveFirstByte && firstByte == 0x47 && strings.EqualFold(filepath.Ext(targetPath), ".mp4") {
		ffmpegPath := FindBinary("ffmpeg", m.configDir)
		if ffmpegPath == "" && !isLoopbackURL(task.URL) {
			if _, fp, terr := m.EnsureToolchain(ctx, false, true, func(msg string) { task.AddLog("info", msg) }); terr == nil {
				ffmpegPath = fp
			}
		}
		if ffmpegPath != "" {
			remuxPath := targetPath + ".remux.mp4"
			cmd := exec.CommandContext(ctx, ffmpegPath, "-y", "-loglevel", "error", "-i", partPath, "-c", "copy", "-bsf:a", "aac_adtstoasc", remuxPath)
			configureSubprocess(cmd)
			if out, rerr := cmd.CombinedOutput(); rerr == nil {
				if st, serr := os.Stat(remuxPath); serr == nil && st.Size() > 0 {
					_ = os.Remove(partPath)
					if err := os.Rename(remuxPath, partPath); err == nil {
						totalWritten = st.Size()
						task.AddLog("success", "Losslessly remuxed MPEG-TS stream into MP4 container")
					}
				}
			} else {
				_ = os.Remove(remuxPath)
				task.AddLog("warn", fmt.Sprintf("FFmpeg remux skipped (%v): %s", rerr, strings.TrimSpace(string(out))))
			}
		}
	}

	_ = os.RemoveAll(segDir)
	task.mu.Lock()
	task.TotalSize = totalWritten
	task.Downloaded = totalWritten
	for _, s := range task.Segments {
		s.State = "completed"
		s.Current = s.End
	}
	task.mu.Unlock()
	return false, nil
}
