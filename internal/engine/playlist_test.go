package engine

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestIsPlaylistOrChannelURL(t *testing.T) {
	cases := []struct {
		name          string
		url           string
		wantPlaylist  bool
		wantCompanion string
	}{
		{"yt_playlist", "https://www.youtube.com/playlist?list=PL123456", true, "https://www.youtube.com/playlist?list=PL123456"},
		{"yt_handle", "https://youtube.com/@SomeCreator/videos", true, "https://youtube.com/@SomeCreator/videos"},
		{"yt_channel", "https://www.youtube.com/channel/UCabcdef", true, "https://www.youtube.com/channel/UCabcdef"},
		{"yt_watch_with_list", "https://www.youtube.com/watch?v=abc123&list=PL999", false, "https://www.youtube.com/playlist?list=PL999"},
		{"yt_watch_plain", "https://www.youtube.com/watch?v=abc123", false, ""},
		{"soundcloud_set", "https://soundcloud.com/artist/sets/album-name", true, "https://soundcloud.com/artist/sets/album-name"},
		{"vimeo_showcase", "https://vimeo.com/showcase/123456", true, "https://vimeo.com/showcase/123456"},
		{"twitch_videos", "https://www.twitch.tv/streamer/videos", true, "https://www.twitch.tv/streamer/videos"},
		{"dailymotion_playlist", "https://www.dailymotion.com/playlist/x7abc", true, "https://www.dailymotion.com/playlist/x7abc"},
		{"direct_http_file", "https://example.com/archive.zip", false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotPL, gotComp := IsPlaylistOrChannelURL(tc.url)
			if gotPL != tc.wantPlaylist || gotComp != tc.wantCompanion {
				t.Fatalf("IsPlaylistOrChannelURL(%q) = (%v, %q), want (%v, %q)", tc.url, gotPL, gotComp, tc.wantPlaylist, tc.wantCompanion)
			}
		})
	}
}

func TestParseYtDlpPlaylistJSON(t *testing.T) {
	raw := `{
		"_type": "playlist",
		"title": "Course: Go Systems",
		"uploader": "DevChannel",
		"extractor_key": "YoutubeTab",
		"entries": [
			{
				"id": "vid1",
				"title": "Intro",
				"duration": 125,
				"thumbnails": [{"url": "https://img.example.com/small.jpg"}, {"url": "https://img.example.com/large.jpg"}]
			},
			{
				"id": "vid2",
				"title": "[Private video]",
				"url": "https://www.youtube.com/watch?v=vid2"
			},
			{
				"_type": "playlist",
				"title": "Nested Tab",
				"entries": [
					{
						"id": "vid3",
						"title": "Concurrency",
						"webpage_url": "https://www.youtube.com/watch?v=vid3",
						"duration": 300
					},
					{
						"id": "vid4",
						"title": "[Deleted video]"
					}
				]
			}
		]
	}`

	settings := DefaultSettings(t.TempDir())
	res, err := parseYtDlpPlaylistJSON([]byte(raw), "https://www.youtube.com/playlist?list=PL1", "", settings)
	if err != nil {
		t.Fatalf("parseYtDlpPlaylistJSON: %v", err)
	}
	if !res.IsPlaylist || res.PlaylistCount != 4 || len(res.Entries) != 4 {
		t.Fatalf("unexpected playlist result: %+v", res)
	}
	if res.Entries[0].URL != "https://www.youtube.com/watch?v=vid1" {
		t.Fatalf("expected constructed YouTube watch URL, got %q", res.Entries[0].URL)
	}
	if res.Entries[0].Thumbnail != "https://img.example.com/large.jpg" {
		t.Fatalf("expected last thumbnail fallback, got %q", res.Entries[0].Thumbnail)
	}
	if !res.Entries[1].Unavailable || !res.Entries[3].Unavailable {
		t.Fatalf("expected private/deleted videos marked unavailable: %+v", res.Entries)
	}
	if res.Entries[2].URL != "https://www.youtube.com/watch?v=vid3" || res.Entries[2].Unavailable {
		t.Fatalf("unexpected nested entry: %+v", res.Entries[2])
	}
	if len(res.Formats) < 5 {
		t.Fatalf("expected default playlist format options, got %d", len(res.Formats))
	}
}

func TestProbeVideoStreamPlaylistWithStub(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script stub only runs on POSIX")
	}

	cfgDir := filepath.Join(t.TempDir(), "cfg")
	binDir := filepath.Join(cfgDir, "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}

	stubPath := filepath.Join(binDir, "yt-dlp")
	stubScript := `#!/bin/sh
args="$*"
case "$args" in
  *"--flat-playlist"*) ;;
  *) echo "missing --flat-playlist" >&2; exit 2 ;;
esac
case "$args" in
  *"--playlist-end"*) ;;
  *) echo "missing --playlist-end" >&2; exit 2 ;;
esac
case "$args" in
  *"--user-agent"*) echo "must not override user-agent on YouTube" >&2; exit 2 ;;
esac
cat <<'EOF'
{"_type":"playlist","title":"Stub Playlist","extractor_key":"YoutubeTab","entries":[{"id":"abc","title":"Ep One","duration":60},{"id":"def","title":"Ep Two","duration":90}]}
EOF
`
	if err := os.WriteFile(stubPath, []byte(stubScript), 0755); err != nil {
		t.Fatalf("write stub yt-dlp: %v", err)
	}

	mgr, err := NewManager(cfgDir)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Shutdown()

	res, err := mgr.ProbeVideoStream(context.Background(), VideoProbeRequest{
		URL:       "https://www.youtube.com/playlist?list=PLSTUB",
		UserAgent: "CustomAgent/1.0",
	})
	if err != nil {
		t.Fatalf("ProbeVideoStream: %v", err)
	}
	if !res.IsPlaylist || res.PlaylistCount != 2 || len(res.Entries) != 2 {
		t.Fatalf("unexpected stub playlist result: %+v", res)
	}
	if !strings.Contains(res.Entries[0].URL, "abc") || res.Entries[1].Title != "Ep Two" {
		t.Fatalf("unexpected stub entries: %+v", res.Entries)
	}
}
