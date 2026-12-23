package engine

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseISO8601DurationAndTemplates(t *testing.T) {
	if got := parseISO8601Duration("PT1H2M3.5S"); got != 3723.5 {
		t.Fatalf("parseISO8601Duration(PT1H2M3.5S) = %v, want 3723.5", got)
	}
	if got := parseISO8601Duration("P1DT30S"); got != 86430 {
		t.Fatalf("parseISO8601Duration(P1DT30S) = %v, want 86430", got)
	}
	if got := expandDASHTemplate("chunk_$RepresentationID$_$Number%04d$_$Time$_$$.m4s", "1080p", 5000000, 7, 14000); got != "chunk_1080p_0007_14000_$.m4s" {
		t.Fatalf("expandDASHTemplate() = %q", got)
	}
}

func TestDASHSegmentTemplateDownload(t *testing.T) {
	initBytes := []byte("DASH-INIT-FMP4-")
	var segs [][]byte
	var expected bytes.Buffer
	expected.Write(initBytes)
	for i := 1; i <= 8; i++ {
		seg := bytes.Repeat([]byte{byte('0' + i)}, 2048)
		segs = append(segs, seg)
		expected.Write(seg)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/vod/manifest.mpd":
			w.Header().Set("Content-Type", "application/dash+xml")
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<MPD type="static" mediaPresentationDuration="PT16S">
  <Period>
    <AdaptationSet contentType="video" mimeType="video/mp4">
      <SegmentTemplate timescale="1000" duration="2000" startNumber="1" initialization="$RepresentationID$/init.mp4" media="$RepresentationID$/seg_$Number%03d$.m4s"/>
      <Representation id="360p" bandwidth="800000" width="640" height="360"/>
      <Representation id="1080p" bandwidth="4500000" width="1920" height="1080" frameRate="30"/>
    </AdaptationSet>
  </Period>
</MPD>`))
		case "/vod/1080p/init.mp4":
			_, _ = w.Write(initBytes)
		default:
			var idx int
			if _, err := fmt.Sscanf(r.URL.Path, "/vod/1080p/seg_%03d.m4s", &idx); err == nil && idx >= 1 && idx <= len(segs) {
				_, _ = w.Write(segs[idx-1])
				return
			}
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmp := t.TempDir()
	mgr, err := NewManager(filepath.Join(tmp, "cfg"))
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Shutdown()

	vp, err := mgr.ProbeVideoStream(context.Background(), VideoProbeRequest{URL: srv.URL + "/vod/manifest.mpd"})
	if err != nil {
		t.Fatalf("ProbeVideoStream DASH: %v", err)
	}
	if vp.Protocol != "dash" || len(vp.Formats) != 2 || vp.Formats[0].Height != 1080 {
		t.Fatalf("unexpected DASH probe result: %+v", vp)
	}

	task, err := mgr.AddDownload(context.Background(), AddDownloadRequest{
		URL:            srv.URL + "/vod/manifest.mpd",
		FileName:       "dash-vod.mp4",
		SaveDir:        filepath.Join(tmp, "dl"),
		Protocol:       "dash",
		FormatID:       vp.Formats[0].ID,
		MaxConnections: 4,
	})
	if err != nil {
		t.Fatalf("AddDownload DASH: %v", err)
	}
	done := waitForStatus(t, mgr, task.ID, StatusCompleted, 10*time.Second)
	got, err := os.ReadFile(done.TargetPath)
	if err != nil {
		t.Fatalf("read DASH output: %v", err)
	}
	if !bytes.Equal(got, expected.Bytes()) {
		t.Fatalf("DASH output mismatch: got %d bytes, want %d bytes", len(got), expected.Len())
	}
}

func TestDASHSegmentTimelinePauseResume(t *testing.T) {
	var seg0Hits atomic.Int32
	segData := bytes.Repeat([]byte("D"), 2048)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tl.mpd":
			w.Header().Set("Content-Type", "application/dash+xml")
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<MPD type="static" mediaPresentationDuration="PT12S">
  <Period>
    <AdaptationSet contentType="video" mimeType="video/mp4">
      <Representation id="v1" bandwidth="2000000" width="1280" height="720">
        <SegmentTemplate timescale="1000" media="seg_$Time$.m4s">
          <SegmentTimeline>
            <S t="0" d="2000" r="5"/>
          </SegmentTimeline>
        </SegmentTemplate>
      </Representation>
    </AdaptationSet>
  </Period>
</MPD>`))
		case "/seg_0.m4s":
			seg0Hits.Add(1)
			_, _ = w.Write(segData)
		default:
			if strings.HasPrefix(r.URL.Path, "/seg_") {
				time.Sleep(180 * time.Millisecond)
				_, _ = w.Write(segData)
				return
			}
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmp := t.TempDir()
	mgr, err := NewManager(filepath.Join(tmp, "cfg"))
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Shutdown()

	task, err := mgr.AddDownload(context.Background(), AddDownloadRequest{
		URL:            srv.URL + "/tl.mpd",
		FileName:       "timeline.mp4",
		SaveDir:        filepath.Join(tmp, "dl"),
		Protocol:       "dash",
		MaxConnections: 1,
	})
	if err != nil {
		t.Fatalf("AddDownload: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if seg0Hits.Load() >= 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	time.Sleep(80 * time.Millisecond)
	if err := mgr.PauseTask(task.ID); err != nil {
		t.Fatalf("PauseTask: %v", err)
	}
	if err := mgr.ResumeTask(task.ID); err != nil {
		t.Fatalf("ResumeTask: %v", err)
	}
	done := waitForStatus(t, mgr, task.ID, StatusCompleted, 10*time.Second)
	if seg0Hits.Load() != 1 {
		t.Fatalf("expected seg_0.m4s cached and fetched once, got %d hits", seg0Hits.Load())
	}
	if done.TotalSize != int64(6*len(segData)) {
		t.Fatalf("unexpected size: got %d, want %d", done.TotalSize, 6*len(segData))
	}
}

func TestDASHSegmentBaseDownload(t *testing.T) {
	payload := bytes.Repeat([]byte("SINGLE-MP4-DASH-"), 1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/base.mpd":
			w.Header().Set("Content-Type", "application/dash+xml")
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<MPD type="static" mediaPresentationDuration="PT10S">
  <Period>
    <AdaptationSet contentType="video" mimeType="video/mp4">
      <Representation id="main" bandwidth="1500000" width="1280" height="720">
        <BaseURL>video.mp4</BaseURL>
        <SegmentBase indexRange="0-100">
          <Initialization range="0-50"/>
        </SegmentBase>
      </Representation>
    </AdaptationSet>
  </Period>
</MPD>`))
		case "/video.mp4":
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmp := t.TempDir()
	mgr, err := NewManager(filepath.Join(tmp, "cfg"))
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Shutdown()

	task, err := mgr.AddDownload(context.Background(), AddDownloadRequest{
		URL:      srv.URL + "/base.mpd",
		FileName: "segbase.mp4",
		SaveDir:  filepath.Join(tmp, "dl"),
		Protocol: "dash",
	})
	if err != nil {
		t.Fatalf("AddDownload SegmentBase: %v", err)
	}
	done := waitForStatus(t, mgr, task.ID, StatusCompleted, 10*time.Second)
	got, err := os.ReadFile(done.TargetPath)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("SegmentBase output mismatch: err=%v len=%d want=%d", err, len(got), len(payload))
	}
}

func TestDASHDualTrackMuxWithStubFFmpeg(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script stub only runs on POSIX")
	}

	videoBytes := []byte("VIDEO-TRACK-DATA")
	audioBytes := []byte("AUDIO-TRACK-DATA")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dual.mpd":
			w.Header().Set("Content-Type", "application/dash+xml")
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<MPD type="static" mediaPresentationDuration="PT4S">
  <Period>
    <AdaptationSet contentType="video" mimeType="video/mp4">
      <Representation id="v1080" bandwidth="4000000" width="1920" height="1080">
        <BaseURL>v.mp4</BaseURL>
        <SegmentBase/>
      </Representation>
    </AdaptationSet>
    <AdaptationSet contentType="audio" mimeType="audio/mp4">
      <Representation id="a128" bandwidth="128000">
        <BaseURL>a.m4a</BaseURL>
        <SegmentBase/>
      </Representation>
    </AdaptationSet>
  </Period>
</MPD>`))
		case "/v.mp4":
			_, _ = w.Write(videoBytes)
		case "/a.m4a":
			_, _ = w.Write(audioBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmp := t.TempDir()
	cfgDir := filepath.Join(tmp, "cfg")
	binDir := filepath.Join(cfgDir, "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}

	stubFF := filepath.Join(binDir, "ffmpeg")
	script := `#!/bin/sh
args="$*"
case "$args" in
  *"-c copy"*) ;;
  *) echo "missing -c copy" >&2; exit 2 ;;
esac
vfile=""
afile=""
out=""
prev=""
for a in "$@"; do
  if [ "$prev" = "-i" ]; then
    if [ -z "$vfile" ]; then vfile="$a"; else afile="$a"; fi
  fi
  prev="$a"
  out="$a"
done
cat "$vfile" "$afile" > "$out"
`
	if err := os.WriteFile(stubFF, []byte(script), 0755); err != nil {
		t.Fatalf("write stub ffmpeg: %v", err)
	}

	mgr, err := NewManager(cfgDir)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Shutdown()

	task, err := mgr.AddDownload(context.Background(), AddDownloadRequest{
		URL:      srv.URL + "/dual.mpd",
		FileName: "dual.mp4",
		SaveDir:  filepath.Join(tmp, "dl"),
		Protocol: "dash",
	})
	if err != nil {
		t.Fatalf("AddDownload dual DASH: %v", err)
	}
	done := waitForStatus(t, mgr, task.ID, StatusCompleted, 10*time.Second)

	got, err := os.ReadFile(done.TargetPath)
	want := append(append([]byte{}, videoBytes...), audioBytes...)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("dual-track mux mismatch: err=%v got=%q want=%q", err, string(got), string(want))
	}
	if _, serr := os.Stat(done.TargetPath + ".dash"); !os.IsNotExist(serr) {
		t.Fatalf("expected .dash cache directory removed after completion")
	}
}

func TestSubtitleOptionsAndYtDlpSubtitleFlags(t *testing.T) {
	if got := sanitizeSubtitleLang("en,es; rm -rf /"); got != "en,esrm-rf" {
		t.Fatalf("sanitizeSubtitleLang = %q", got)
	}
	opts := buildSubtitleOptions(
		map[string][]ytDlpSubTrack{"fr": {{Name: "French"}}, "en": {{Name: "English"}}},
		map[string][]ytDlpSubTrack{"en": {{Name: "English Auto"}}, "ar": {{Name: "Arabic"}}},
	)
	if len(opts) != 3 || opts[0].Lang != "en" || opts[0].Auto || opts[1].Lang != "fr" || opts[2].Lang != "ar" || !opts[2].Auto {
		t.Fatalf("unexpected subtitle options: %+v", opts)
	}

	if runtime.GOOS == "windows" {
		t.Skip("shell script stub only runs on POSIX")
	}

	tmp := t.TempDir()
	cfgDir := filepath.Join(tmp, "cfg")
	binDir := filepath.Join(cfgDir, "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}

	if err := os.WriteFile(filepath.Join(binDir, "ffmpeg"), []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatalf("write stub ffmpeg: %v", err)
	}

	stubYT := filepath.Join(binDir, "yt-dlp")
	script := `#!/bin/sh
args="$*"
for req in "--write-subs" "--sub-langs en" "--write-auto-subs" "--embed-subs" "--no-simulate" "--progress"; do
  case "$args" in
    *"$req"*) ;;
    *) echo "missing $req in: $args" >&2; exit 2 ;;
  esac
done
case "$args" in
  *"--user-agent"*) echo "must not override user-agent on YouTube" >&2; exit 2 ;;
esac
outtpl=""
prev=""
for a in "$@"; do
  if [ "$prev" = "-o" ]; then outtpl="$a"; fi
  prev="$a"
done
outpath="${outtpl%.%(ext)s}.mp4"
printf "STUB-VIDEO-WITH-SUBS" > "$outpath"
echo "HYPERIDM|20|20|20|100|0|1|1"
echo "[EmbedSubtitle] Embedding subtitles in $outpath"
echo "HYPERIDM_OUT:$outpath"
`
	if err := os.WriteFile(stubYT, []byte(script), 0755); err != nil {
		t.Fatalf("write stub yt-dlp: %v", err)
	}

	mgr, err := NewManager(cfgDir)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Shutdown()

	task, err := mgr.AddDownload(context.Background(), AddDownloadRequest{
		URL:            "https://www.youtube.com/watch?v=subtest",
		FileName:       "subbed.mp4",
		SaveDir:        filepath.Join(tmp, "dl"),
		Protocol:       "ytdlp",
		FormatID:       "height:1080",
		SubtitleLang:   "en",
		EmbedSubtitles: true,
		AutoSubtitles:  true,
		UserAgent:      "ShouldNotPass/1.0",
	})
	if err != nil {
		t.Fatalf("AddDownload subtitle test: %v", err)
	}
	done := waitForStatus(t, mgr, task.ID, StatusCompleted, 10*time.Second)
	if done.SubtitleLang != "en" || !done.EmbedSubtitles || !done.AutoSubtitles {
		t.Fatalf("subtitle task fields lost: %+v", done)
	}
}
