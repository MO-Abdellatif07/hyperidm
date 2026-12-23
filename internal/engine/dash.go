package engine

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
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

// DASHSegment describes one downloadable segment inside a DASH Representation.
type DASHSegment struct {
	Index     int
	URL       string
	ByteRange string // optional "bytes=start-end"
}

// DASHTrack represents one video or audio Representation parsed from an MPD manifest.
type DASHTrack struct {
	ID          string
	Kind        string // "video" | "audio"
	Width       int
	Height      int
	FPS         float64
	Bandwidth   int64
	MimeType    string
	Codecs      string
	InitURL     string
	InitRange   string
	Segments    []DASHSegment
	DurationSec float64
}

// DASHProbeInfo holds parsed metadata and selectable formats for a DASH MPD manifest.
type DASHProbeInfo struct {
	URL           string
	IsLive        bool
	HasDRM        bool
	TotalDuration float64
	VideoTracks   []DASHTrack
	AudioTracks   []DASHTrack
	Formats       []VideoFormatOption
	SuggestedName string
}

type mpdXML struct {
	Type                      string         `xml:"type,attr"`
	MediaPresentationDuration string         `xml:"mediaPresentationDuration,attr"`
	BaseURLs                  []string       `xml:"BaseURL"`
	Periods                   []mpdPeriodXML `xml:"Period"`
}

type mpdPeriodXML struct {
	Duration       string        `xml:"duration,attr"`
	BaseURLs       []string      `xml:"BaseURL"`
	AdaptationSets []mpdAdaptXML `xml:"AdaptationSet"`
}

type mpdAdaptXML struct {
	ContentType       string             `xml:"contentType,attr"`
	MimeType          string             `xml:"mimeType,attr"`
	Codecs            string             `xml:"codecs,attr"`
	Width             int                `xml:"width,attr"`
	Height            int                `xml:"height,attr"`
	FrameRate         string             `xml:"frameRate,attr"`
	BaseURLs          []string           `xml:"BaseURL"`
	SegmentTemplate   *mpdSegTemplateXML `xml:"SegmentTemplate"`
	SegmentList       *mpdSegListXML     `xml:"SegmentList"`
	SegmentBase       *mpdSegBaseXML     `xml:"SegmentBase"`
	ContentProtection []mpdProtXML       `xml:"ContentProtection"`
	Representations   []mpdRepXML        `xml:"Representation"`
}

type mpdRepXML struct {
	ID                string             `xml:"id,attr"`
	Bandwidth         int64              `xml:"bandwidth,attr"`
	MimeType          string             `xml:"mimeType,attr"`
	Codecs            string             `xml:"codecs,attr"`
	Width             int                `xml:"width,attr"`
	Height            int                `xml:"height,attr"`
	FrameRate         string             `xml:"frameRate,attr"`
	BaseURLs          []string           `xml:"BaseURL"`
	SegmentTemplate   *mpdSegTemplateXML `xml:"SegmentTemplate"`
	SegmentList       *mpdSegListXML     `xml:"SegmentList"`
	SegmentBase       *mpdSegBaseXML     `xml:"SegmentBase"`
	ContentProtection []mpdProtXML       `xml:"ContentProtection"`
}

type mpdProtXML struct {
	SchemeIDURI string `xml:"schemeIdUri,attr"`
}

type mpdSegTemplateXML struct {
	Timescale       int64              `xml:"timescale,attr"`
	Duration        int64              `xml:"duration,attr"`
	StartNumber     *int64             `xml:"startNumber,attr"`
	Initialization  string             `xml:"initialization,attr"`
	Media           string             `xml:"media,attr"`
	SegmentTimeline *mpdSegTimelineXML `xml:"SegmentTimeline"`
}

type mpdSegTimelineXML struct {
	Items []mpdSegTimelineS `xml:"S"`
}

type mpdSegTimelineS struct {
	T *int64 `xml:"t,attr"`
	D int64  `xml:"d,attr"`
	R int64  `xml:"r,attr"`
}

type mpdSegListXML struct {
	Initialization *mpdInitXML    `xml:"Initialization"`
	SegmentURLs    []mpdSegURLXML `xml:"SegmentURL"`
}

type mpdSegBaseXML struct {
	IndexRange     string      `xml:"indexRange,attr"`
	Initialization *mpdInitXML `xml:"Initialization"`
}

type mpdInitXML struct {
	SourceURL string `xml:"sourceURL,attr"`
	Range     string `xml:"range,attr"`
}

type mpdSegURLXML struct {
	Media      string `xml:"media,attr"`
	MediaRange string `xml:"mediaRange,attr"`
}

var (
	isoDurRe       = regexp.MustCompile(`^P(?:(\d+(?:\.\d+)?)D)?(?:T(?:(\d+(?:\.\d+)?)H)?(?:(\d+(?:\.\d+)?)M)?(?:(\d+(?:\.\d+)?)S)?)?$`)
	dashTemplateRe = regexp.MustCompile(`\$\$|\$(RepresentationID|Bandwidth|Number|Time)(%0(\d+)d)?\$`)
)

func parseISO8601Duration(raw string) float64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	m := isoDurRe.FindStringSubmatch(s)
	if m == nil {
		return 0
	}
	var total float64
	if m[1] != "" {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil {
			total += v * 86400
		}
	}
	if m[2] != "" {
		if v, err := strconv.ParseFloat(m[2], 64); err == nil {
			total += v * 3600
		}
	}
	if m[3] != "" {
		if v, err := strconv.ParseFloat(m[3], 64); err == nil {
			total += v * 60
		}
	}
	if m[4] != "" {
		if v, err := strconv.ParseFloat(m[4], 64); err == nil {
			total += v
		}
	}
	return total
}

func parseFrameRate(raw string) float64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	if strings.Contains(s, "/") {
		parts := strings.SplitN(s, "/", 2)
		num, err1 := strconv.ParseFloat(parts[0], 64)
		den, err2 := strconv.ParseFloat(parts[1], 64)
		if err1 == nil && err2 == nil && den > 0 {
			return num / den
		}
		return 0
	}
	v, _ := strconv.ParseFloat(s, 64)
	return v
}

func expandDASHTemplate(tmpl, repID string, bandwidth, number, segTime int64) string {
	return dashTemplateRe.ReplaceAllStringFunc(tmpl, func(tok string) string {
		if tok == "$$" {
			return "$"
		}
		m := dashTemplateRe.FindStringSubmatch(tok)
		if len(m) < 2 {
			return tok
		}
		kind := m[1]
		width := 0
		if len(m) >= 4 && m[3] != "" {
			width, _ = strconv.Atoi(m[3])
		}
		switch kind {
		case "RepresentationID":
			return repID
		case "Bandwidth":
			return strconv.FormatInt(bandwidth, 10)
		case "Number":
			if width > 0 {
				return fmt.Sprintf("%0*d", width, number)
			}
			return strconv.FormatInt(number, 10)
		case "Time":
			if width > 0 {
				return fmt.Sprintf("%0*d", width, segTime)
			}
			return strconv.FormatInt(segTime, 10)
		default:
			return tok
		}
	})
}

func resolveBaseURL(baseStr, refStr string) string {
	ref := strings.TrimSpace(refStr)
	if ref == "" {
		return baseStr
	}
	base, err := url.Parse(baseStr)
	if err != nil {
		return ref
	}
	u, err := base.Parse(ref)
	if err != nil {
		return ref
	}
	return u.String()
}

func formatDASHRange(r string) string {
	r = strings.TrimSpace(r)
	if r == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(r), "bytes=") {
		return r
	}
	return "bytes=" + r
}

func hasNonEmptyProtection(list []mpdProtXML) bool {
	for _, cp := range list {
		if strings.TrimSpace(cp.SchemeIDURI) != "" {
			return true
		}
	}
	return false
}

func mergeSegTemplate(parent, child *mpdSegTemplateXML) *mpdSegTemplateXML {
	if parent == nil && child == nil {
		return nil
	}
	if parent == nil {
		return child
	}
	if child == nil {
		return parent
	}
	merged := *parent
	if child.Timescale > 0 {
		merged.Timescale = child.Timescale
	}
	if child.Duration > 0 {
		merged.Duration = child.Duration
	}
	if child.StartNumber != nil {
		merged.StartNumber = child.StartNumber
	}
	if child.Initialization != "" {
		merged.Initialization = child.Initialization
	}
	if child.Media != "" {
		merged.Media = child.Media
	}
	if child.SegmentTimeline != nil {
		merged.SegmentTimeline = child.SegmentTimeline
	}
	return &merged
}

func classifyDASHKind(contentType, mimeType, codecs string) string {
	ct := strings.ToLower(strings.TrimSpace(contentType))
	mt := strings.ToLower(strings.TrimSpace(mimeType))
	if ct == "video" || strings.HasPrefix(mt, "video/") {
		return "video"
	}
	if ct == "audio" || strings.HasPrefix(mt, "audio/") {
		return "audio"
	}
	cc := strings.ToLower(codecs)
	if strings.Contains(cc, "avc") || strings.Contains(cc, "hev") || strings.Contains(cc, "hvc") || strings.Contains(cc, "vp09") || strings.Contains(cc, "av01") {
		return "video"
	}
	if strings.Contains(cc, "mp4a") || strings.Contains(cc, "opus") || strings.Contains(cc, "ac-3") {
		return "audio"
	}
	return ""
}

// ParseDASHManifest parses an MPEG-DASH MPD XML document into selectable video/audio tracks.
func ParseDASHManifest(xmlText string, manifestURL string) (*DASHProbeInfo, error) {
	var mpd mpdXML
	if err := xml.Unmarshal([]byte(xmlText), &mpd); err != nil {
		return nil, fmt.Errorf("failed to parse DASH manifest: %w", err)
	}

	totalDur := parseISO8601Duration(mpd.MediaPresentationDuration)
	mpdBase := manifestURL
	if len(mpd.BaseURLs) > 0 {
		mpdBase = resolveBaseURL(mpdBase, mpd.BaseURLs[0])
	}

	info := &DASHProbeInfo{
		URL:           manifestURL,
		IsLive:        strings.EqualFold(mpd.Type, "dynamic"),
		TotalDuration: totalDur,
		SuggestedName: SanitizeWindowsFilename(strings.TrimSuffix(extractFilename("", manifestURL, ""), ".mpd") + ".mp4"),
	}
	if info.SuggestedName == ".mp4" || info.SuggestedName == "manifest.mp4" || info.SuggestedName == "download.mp4" {
		info.SuggestedName = "video.mp4"
	}

	const maxSegments = 20000

	for _, period := range mpd.Periods {
		periodBase := mpdBase
		if len(period.BaseURLs) > 0 {
			periodBase = resolveBaseURL(periodBase, period.BaseURLs[0])
		}
		periodDur := parseISO8601Duration(period.Duration)
		if periodDur <= 0 {
			periodDur = totalDur
		}

		for _, aset := range period.AdaptationSets {
			asetBase := periodBase
			if len(aset.BaseURLs) > 0 {
				asetBase = resolveBaseURL(asetBase, aset.BaseURLs[0])
			}
			asetDRM := hasNonEmptyProtection(aset.ContentProtection)

			for _, rep := range aset.Representations {
				if asetDRM || hasNonEmptyProtection(rep.ContentProtection) {
					info.HasDRM = true
				}
				repBase := asetBase
				if len(rep.BaseURLs) > 0 {
					repBase = resolveBaseURL(repBase, rep.BaseURLs[0])
				}

				mime := rep.MimeType
				if mime == "" {
					mime = aset.MimeType
				}
				codecs := rep.Codecs
				if codecs == "" {
					codecs = aset.Codecs
				}
				kind := classifyDASHKind(aset.ContentType, mime, codecs)
				if kind != "video" && kind != "audio" {
					continue
				}

				width := rep.Width
				if width == 0 {
					width = aset.Width
				}
				height := rep.Height
				if height == 0 {
					height = aset.Height
				}
				fpsStr := rep.FrameRate
				if fpsStr == "" {
					fpsStr = aset.FrameRate
				}
				repID := strings.TrimSpace(rep.ID)
				if repID == "" {
					repID = fmt.Sprintf("%s-%d-%d", kind, height, rep.Bandwidth)
				}

				track := DASHTrack{
					ID:          repID,
					Kind:        kind,
					Width:       width,
					Height:      height,
					FPS:         parseFrameRate(fpsStr),
					Bandwidth:   rep.Bandwidth,
					MimeType:    mime,
					Codecs:      codecs,
					DurationSec: periodDur,
				}

				tmpl := mergeSegTemplate(aset.SegmentTemplate, rep.SegmentTemplate)
				segList := rep.SegmentList
				if segList == nil {
					segList = aset.SegmentList
				}
				segBase := rep.SegmentBase
				if segBase == nil {
					segBase = aset.SegmentBase
				}

				switch {
				case tmpl != nil && tmpl.Media != "":
					ts := tmpl.Timescale
					if ts <= 0 {
						ts = 1
					}
					startNum := int64(1)
					if tmpl.StartNumber != nil {
						startNum = *tmpl.StartNumber
					}
					if tmpl.Initialization != "" {
						initRef := expandDASHTemplate(tmpl.Initialization, repID, rep.Bandwidth, startNum, 0)
						track.InitURL = resolveBaseURL(repBase, initRef)
					}

					if tmpl.SegmentTimeline != nil && len(tmpl.SegmentTimeline.Items) > 0 {
						var curTime int64
						curNum := startNum
						segIdx := 0
						periodEndTicks := int64(periodDur * float64(ts))
						for _, s := range tmpl.SegmentTimeline.Items {
							if s.D <= 0 {
								continue
							}
							if s.T != nil {
								curTime = *s.T
							}
							repeats := int64(1)
							if s.R > 0 {
								repeats = 1 + s.R
							} else if s.R < 0 && periodEndTicks > curTime {
								repeats = (periodEndTicks - curTime + s.D - 1) / s.D
							}
							for k := int64(0); k < repeats && segIdx < maxSegments; k++ {
								mediaRef := expandDASHTemplate(tmpl.Media, repID, rep.Bandwidth, curNum, curTime)
								track.Segments = append(track.Segments, DASHSegment{
									Index: segIdx,
									URL:   resolveBaseURL(repBase, mediaRef),
								})
								segIdx++
								curNum++
								curTime += s.D
							}
						}
					} else if tmpl.Duration > 0 && periodDur > 0 {
						count := int(math.Ceil((periodDur * float64(ts)) / float64(tmpl.Duration)))
						if count > maxSegments {
							count = maxSegments
						}
						for i := 0; i < count; i++ {
							num := startNum + int64(i)
							segTime := int64(i) * tmpl.Duration
							mediaRef := expandDASHTemplate(tmpl.Media, repID, rep.Bandwidth, num, segTime)
							track.Segments = append(track.Segments, DASHSegment{
								Index: i,
								URL:   resolveBaseURL(repBase, mediaRef),
							})
						}
					}

				case segList != nil && len(segList.SegmentURLs) > 0:
					if segList.Initialization != nil {
						if segList.Initialization.SourceURL != "" {
							track.InitURL = resolveBaseURL(repBase, segList.Initialization.SourceURL)
						} else {
							track.InitURL = repBase
						}
						track.InitRange = formatDASHRange(segList.Initialization.Range)
					}
					for i, su := range segList.SegmentURLs {
						u := repBase
						if su.Media != "" {
							u = resolveBaseURL(repBase, su.Media)
						}
						track.Segments = append(track.Segments, DASHSegment{
							Index:     i,
							URL:       u,
							ByteRange: formatDASHRange(su.MediaRange),
						})
					}

				case segBase != nil || len(rep.BaseURLs) > 0:
					// Download the complete single-file representation (preserves init moov + media mdat intact).
					track.Segments = append(track.Segments, DASHSegment{
						Index: 0,
						URL:   repBase,
					})
				}

				if len(track.Segments) == 0 {
					continue
				}
				if kind == "video" {
					info.VideoTracks = append(info.VideoTracks, track)
				} else {
					info.AudioTracks = append(info.AudioTracks, track)
				}
			}
		}
		// Prefer first period when multiple periods exist
		if len(info.VideoTracks) > 0 || len(info.AudioTracks) > 0 {
			break
		}
	}

	sort.Slice(info.VideoTracks, func(i, j int) bool {
		if info.VideoTracks[i].Height != info.VideoTracks[j].Height {
			return info.VideoTracks[i].Height > info.VideoTracks[j].Height
		}
		return info.VideoTracks[i].Bandwidth > info.VideoTracks[j].Bandwidth
	})
	sort.Slice(info.AudioTracks, func(i, j int) bool {
		return info.AudioTracks[i].Bandwidth > info.AudioTracks[j].Bandwidth
	})

	var bestAudioBW int64
	if len(info.AudioTracks) > 0 {
		bestAudioBW = info.AudioTracks[0].Bandwidth
	}
	for _, vt := range info.VideoTracks {
		mbps := float64(vt.Bandwidth) / 1_000_000.0
		var label string
		if vt.Height > 0 {
			label = fmt.Sprintf("%dp (%.1f Mbps) [DASH]", vt.Height, mbps)
		} else {
			label = fmt.Sprintf("%.1f Mbps [DASH]", mbps)
		}
		var approx int64
		if totalDur > 0 && (vt.Bandwidth+bestAudioBW) > 0 {
			approx = int64(float64(vt.Bandwidth+bestAudioBW) * totalDur / 8.0)
		}
		info.Formats = append(info.Formats, VideoFormatOption{
			ID:         "dash:" + vt.ID,
			Label:      label,
			Protocol:   "dash",
			Ext:        "mp4",
			Height:     vt.Height,
			FPS:        vt.FPS,
			SizeApprox: approx,
		})
	}
	if len(info.AudioTracks) > 0 {
		at := info.AudioTracks[0]
		var approx int64
		if totalDur > 0 && at.Bandwidth > 0 {
			approx = int64(float64(at.Bandwidth) * totalDur / 8.0)
		}
		info.Formats = append(info.Formats, VideoFormatOption{
			ID:         "dash-audio:" + at.ID,
			Label:      "Audio Only — M4A [DASH]",
			Protocol:   "dash",
			Ext:        "m4a",
			SizeApprox: approx,
			AudioOnly:  true,
		})
	}

	return info, nil
}

// ProbeDASH fetches and parses an MPEG-DASH MPD manifest.
func ProbeDASH(ctx context.Context, rawURL string, req ProbeRequest, client *http.Client, settings Settings) (*DASHProbeInfo, error) {
	body, finalURL, err := fetchPlaylistText(ctx, rawURL, req.Headers, req.Cookies, req.Referer, req.UserAgent, req.Username, req.Password, settings.DefaultUserAgent, client)
	if err != nil {
		return nil, err
	}
	return ParseDASHManifest(body, finalURL.String())
}

func selectDASHTracks(info *DASHProbeInfo, formatID string) (video *DASHTrack, audio *DASHTrack) {
	fid := strings.TrimSpace(formatID)
	if strings.HasPrefix(fid, "dash-audio:") {
		want := strings.TrimPrefix(fid, "dash-audio:")
		for i := range info.AudioTracks {
			if info.AudioTracks[i].ID == want {
				return nil, &info.AudioTracks[i]
			}
		}
		if len(info.AudioTracks) > 0 {
			return nil, &info.AudioTracks[0]
		}
		return nil, nil
	}
	if fid == "audio-m4a" || fid == "audio-mp3" {
		if len(info.AudioTracks) > 0 {
			return nil, &info.AudioTracks[0]
		}
		return nil, nil
	}

	if strings.HasPrefix(fid, "dash:") {
		want := strings.TrimPrefix(fid, "dash:")
		for i := range info.VideoTracks {
			if info.VideoTracks[i].ID == want {
				video = &info.VideoTracks[i]
				break
			}
		}
	} else if strings.HasPrefix(fid, "height:") {
		maxH, _ := strconv.Atoi(strings.TrimPrefix(fid, "height:"))
		for i := range info.VideoTracks {
			if maxH > 0 && info.VideoTracks[i].Height <= maxH {
				video = &info.VideoTracks[i]
				break
			}
		}
	}
	if video == nil && len(info.VideoTracks) > 0 {
		video = &info.VideoTracks[0]
	}
	if len(info.AudioTracks) > 0 {
		audio = &info.AudioTracks[0]
	}
	return video, audio
}

func concatTrackFiles(initFile string, segFiles []string, destPath string) (int64, error) {
	outFile, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return 0, err
	}
	var total int64
	copyOne := func(src string) error {
		in, err := os.Open(src)
		if err != nil {
			return err
		}
		n, cerr := io.Copy(outFile, in)
		_ = in.Close()
		total += n
		return cerr
	}
	if initFile != "" {
		if err := copyOne(initFile); err != nil {
			_ = outFile.Close()
			return 0, err
		}
	}
	for _, sf := range segFiles {
		if err := copyOne(sf); err != nil {
			_ = outFile.Close()
			return 0, err
		}
	}
	_ = outFile.Sync()
	if err := outFile.Close(); err != nil {
		return 0, err
	}
	return total, nil
}

func (m *Manager) downloadDASH(ctx context.Context, task *DownloadTask, client *http.Client) (bool, error) {
	task.mu.Lock()
	rawURL := task.URL
	formatID := task.FormatID
	targetPath := task.TargetPath
	maxConns := task.MaxConnections
	headers := task.Headers
	cookies := task.Cookies
	referer := task.Referer
	ua := task.UserAgent
	user := task.Username
	pass := task.Password
	task.mu.Unlock()

	settings := m.getSettingsSnapshot()
	info, err := ProbeDASH(ctx, rawURL, ProbeRequest{
		URL:       rawURL,
		Headers:   headers,
		Cookies:   cookies,
		Referer:   referer,
		UserAgent: ua,
		Username:  user,
		Password:  pass,
	}, client, settings)
	if err != nil {
		return false, err
	}

	if info.IsLive || info.HasDRM || (len(info.VideoTracks) == 0 && len(info.AudioTracks) == 0) {
		reason := "no downloadable tracks"
		if info.IsLive {
			reason = "live/dynamic MPD stream"
		} else if info.HasDRM {
			reason = "DRM-protected MPD manifest"
		}
		task.AddLog("info", fmt.Sprintf("Delegating DASH stream to extractor (%s)", reason))
		return true, m.downloadYTDLP(ctx, task)
	}

	videoTrack, audioTrack := selectDASHTracks(info, formatID)
	if videoTrack == nil && audioTrack == nil {
		task.AddLog("info", "No matching DASH tracks found; delegating to extractor")
		return true, m.downloadYTDLP(ctx, task)
	}

	type dashJob struct {
		trackName string
		init      bool
		index     int
		url       string
		byteRange string
		dest      string
	}

	segDir := targetPath + ".dash"
	var jobs []dashJob
	var videoInitFile, audioInitFile string
	var videoSegFiles, audioSegFiles []string

	enqueueTrack := func(name string, tr *DASHTrack) error {
		subDir := filepath.Join(segDir, name)
		if err := os.MkdirAll(subDir, 0755); err != nil {
			return err
		}
		if tr.InitURL != "" {
			initPath := filepath.Join(subDir, "init.bin")
			if name == "video" {
				videoInitFile = initPath
			} else {
				audioInitFile = initPath
			}
			jobs = append(jobs, dashJob{
				trackName: name,
				init:      true,
				url:       tr.InitURL,
				byteRange: tr.InitRange,
				dest:      initPath,
			})
		}
		for _, seg := range tr.Segments {
			dest := filepath.Join(subDir, fmt.Sprintf("seg_%06d.bin", seg.Index))
			if name == "video" {
				videoSegFiles = append(videoSegFiles, dest)
			} else {
				audioSegFiles = append(audioSegFiles, dest)
			}
			jobs = append(jobs, dashJob{
				trackName: name,
				index:     seg.Index,
				url:       seg.URL,
				byteRange: seg.ByteRange,
				dest:      dest,
			})
		}
		return nil
	}

	if videoTrack != nil {
		if err := enqueueTrack("video", videoTrack); err != nil {
			return false, err
		}
	}
	if audioTrack != nil {
		if err := enqueueTrack("audio", audioTrack); err != nil {
			return false, err
		}
	}

	totalJobs := len(jobs)
	displayBuckets := totalJobs
	if displayBuckets > 32 {
		displayBuckets = 32
	}
	bucketCounts := make([]int, displayBuckets)
	bucketTotals := make([]int, displayBuckets)
	for i := 0; i < totalJobs; i++ {
		b := (i * displayBuckets) / totalJobs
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
	task.addLogLocked("info", fmt.Sprintf("Downloading %d DASH segments (video=%v, audio=%v, duration=%.1fs)", totalJobs, videoTrack != nil, audioTrack != nil, info.TotalDuration))
	task.mu.Unlock()

	downloadOne := func(dlCtx context.Context, j dashJob) (int64, error) {
		var lastErr error
		for attempt := 0; attempt < 4; attempt++ {
			if attempt > 0 {
				select {
				case <-dlCtx.Done():
					return 0, dlCtx.Err()
				case <-time.After(time.Duration(attempt) * 350 * time.Millisecond):
				}
			}
			req, err := http.NewRequestWithContext(dlCtx, http.MethodGet, j.url, nil)
			if err != nil {
				return 0, err
			}
			applyRequestHeaders(req, headers, cookies, referer, ua, user, pass, settings.DefaultUserAgent)
			if j.byteRange != "" {
				req.Header.Set("Range", j.byteRange)
			}
			resp, err := client.Do(req)
			if err != nil {
				lastErr = err
				continue
			}
			if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
				_ = resp.Body.Close()
				lastErr = fmt.Errorf("DASH segment HTTP %d for %s", resp.StatusCode, j.url)
				continue
			}

			tmp := j.dest + ".tmp"
			f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
			if err != nil {
				_ = resp.Body.Close()
				return 0, err
			}

			buf := make([]byte, 32*1024)
			var written int64
			var readErr error
			for {
				n, rerr := resp.Body.Read(buf)
				if n > 0 {
					if err := m.globalLimiter.WaitN(dlCtx, n); err != nil {
						readErr = err
						break
					}
					if err := task.limiter.WaitN(dlCtx, n); err != nil {
						readErr = err
						break
					}
					if _, werr := f.Write(buf[:n]); werr != nil {
						readErr = werr
						break
					}
					written += int64(n)
				}
				if rerr != nil {
					if rerr != io.EOF {
						readErr = rerr
					}
					break
				}
			}
			_ = resp.Body.Close()
			if cerr := f.Close(); cerr != nil && readErr == nil {
				readErr = cerr
			}
			if readErr != nil {
				_ = os.Remove(tmp)
				lastErr = readErr
				continue
			}
			if err := os.Rename(tmp, j.dest); err != nil {
				_ = os.Remove(tmp)
				return 0, err
			}
			return written, nil
		}
		return 0, lastErr
	}

	workers := maxConns
	if workers < 1 {
		workers = 4
	}
	if workers > 16 {
		workers = 16
	}
	if workers > totalJobs {
		workers = totalJobs
	}

	type indexedJob struct {
		seq int
		job dashJob
	}
	workCh := make(chan indexedJob, totalJobs)
	for i, j := range jobs {
		workCh <- indexedJob{seq: i, job: j}
	}
	close(workCh)

	var (
		completedCount atomic.Int64
		dlCtx, cancel  = context.WithCancel(ctx)
		wg             sync.WaitGroup
		errMu          sync.Mutex
		firstErr       error
		bucketMu       sync.Mutex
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

	markBucket := func(seq int, bytesAdded int64, active bool) {
		b := (seq * displayBuckets) / totalJobs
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
				task.TotalSize = avg * int64(totalJobs)
			}
		}
		task.mu.Unlock()
	}

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ij := range workCh {
				if dlCtx.Err() != nil {
					return
				}
				if st, serr := os.Stat(ij.job.dest); serr == nil && st.Size() > 0 {
					completedCount.Add(1)
					markBucket(ij.seq, st.Size(), false)
					continue
				}
				task.mu.Lock()
				task.ActiveConnections++
				task.mu.Unlock()
				markBucket(ij.seq, 0, true)

				nBytes, derr := downloadOne(dlCtx, ij.job)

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
				markBucket(ij.seq, nBytes, false)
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

	task.mu.Lock()
	task.Status = StatusMerging
	task.ActiveConnections = 0
	task.addLogLocked("info", "Merging DASH segments into output container...")
	task.mu.Unlock()
	m.broadcastTask(task)

	partPath := targetPath + ".part"
	var totalWritten int64

	if videoTrack != nil && audioTrack != nil {
		videoTrackFile := filepath.Join(segDir, "video.track")
		audioTrackFile := filepath.Join(segDir, "audio.track")
		if _, err := concatTrackFiles(videoInitFile, videoSegFiles, videoTrackFile); err != nil {
			return false, fmt.Errorf("failed to assemble DASH video track: %w", err)
		}
		if _, err := concatTrackFiles(audioInitFile, audioSegFiles, audioTrackFile); err != nil {
			return false, fmt.Errorf("failed to assemble DASH audio track: %w", err)
		}

		ffmpegPath := FindBinary("ffmpeg", m.configDir)
		if ffmpegPath == "" && !isLoopbackURL(task.URL) {
			if _, fp, terr := m.EnsureToolchain(ctx, false, true, func(msg string) { task.AddLog("info", msg) }); terr == nil {
				ffmpegPath = fp
			}
		}
		if ffmpegPath == "" {
			return false, errors.New("FFmpeg is required to mux separate DASH video and audio tracks")
		}

		remuxPath := targetPath + ".remux.mp4"
		cmd := exec.CommandContext(ctx, ffmpegPath, "-y", "-loglevel", "error", "-i", videoTrackFile, "-i", audioTrackFile, "-c", "copy", "-movflags", "+faststart", remuxPath)
		configureSubprocess(cmd)
		if out, rerr := cmd.CombinedOutput(); rerr != nil {
			_ = os.Remove(remuxPath)
			return false, fmt.Errorf("FFmpeg DASH mux failed (%v): %s", rerr, strings.TrimSpace(string(out)))
		}
		st, serr := os.Stat(remuxPath)
		if serr != nil || st.Size() == 0 {
			_ = os.Remove(remuxPath)
			return false, errors.New("FFmpeg produced empty output while muxing DASH tracks")
		}
		if err := os.Rename(remuxPath, partPath); err != nil {
			_ = os.Remove(remuxPath)
			return false, err
		}
		totalWritten = st.Size()
		task.AddLog("success", "Losslessly muxed DASH video + audio tracks into MP4")
	} else if videoTrack != nil {
		n, err := concatTrackFiles(videoInitFile, videoSegFiles, partPath)
		if err != nil {
			return false, err
		}
		totalWritten = n
	} else {
		n, err := concatTrackFiles(audioInitFile, audioSegFiles, partPath)
		if err != nil {
			return false, err
		}
		totalWritten = n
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
