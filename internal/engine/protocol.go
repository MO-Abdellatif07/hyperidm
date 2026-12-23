package engine

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// streamingHosts contains domains handled directly by the yt-dlp extractor engine.
var streamingHosts = []string{
	"youtube.com",
	"youtu.be",
	"youtube-nocookie.com",
	"music.youtube.com",
	"vimeo.com",
	"tiktok.com",
	"twitch.tv",
	"x.com",
	"twitter.com",
	"instagram.com",
	"facebook.com",
	"fb.watch",
	"reddit.com",
	"v.redd.it",
	"dailymotion.com",
	"dai.ly",
	"bilibili.com",
	"b23.tv",
	"soundcloud.com",
	"rumble.com",
	"odysee.com",
	"streamable.com",
	"loom.com",
	"wistia.com",
	"wistia.net",
	"ted.com",
	"kick.com",
	"nicovideo.jp",
	"ok.ru",
	"vk.com",
	"vkvideo.ru",
}

// ClassifyURLProtocol determines whether a URL should use "http", "hls", "dash", or "ytdlp".
func ClassifyURLProtocol(rawURL, contentType string) string {
	rawURL = strings.TrimSpace(rawURL)
	ct := strings.ToLower(contentType)

	if strings.Contains(ct, "mpegurl") || strings.Contains(ct, "vnd.apple.mpegurl") || strings.Contains(ct, "x-mpegurl") {
		return "hls"
	}
	if strings.Contains(ct, "dash+xml") {
		return "dash"
	}
	if strings.Contains(ct, "vnd.ms-sstr+xml") {
		return "ytdlp"
	}

	u, err := url.Parse(rawURL)
	if err != nil {
		return "http"
	}

	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "rtmp", "rtmps", "rtsp", "rtsps", "mms", "mmsh":
		return "ytdlp"
	}

	p := strings.ToLower(u.Path)
	q := strings.ToLower(u.RawQuery)
	if strings.HasSuffix(p, ".m3u8") || strings.HasSuffix(p, ".m3u") || strings.Contains(q, ".m3u8") {
		return "hls"
	}
	if strings.HasSuffix(p, ".mpd") || strings.Contains(q, ".mpd") {
		return "dash"
	}
	if strings.HasSuffix(p, ".f4m") || strings.Contains(p, ".ism/manifest") || strings.HasSuffix(p, ".ism") {
		return "ytdlp"
	}

	host := strings.ToLower(u.Hostname())
	host = strings.TrimPrefix(host, "www.")
	host = strings.TrimPrefix(host, "m.")
	for _, sh := range streamingHosts {
		if host == sh || strings.HasSuffix(host, "."+sh) {
			return "ytdlp"
		}
	}

	return "http"
}

// IsStreamingHost checks whether rawURL belongs to a known streaming platform host.
func IsStreamingHost(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	host = strings.TrimPrefix(host, "www.")
	host = strings.TrimPrefix(host, "m.")
	for _, sh := range streamingHosts {
		if host == sh || strings.HasSuffix(host, "."+sh) {
			return true
		}
	}
	return false
}

// IsPlaylistOrChannelURL reports whether rawURL points directly to a playlist or channel,
// and optionally returns a companion playlist URL when a single watch link carries a list query parameter.
func IsPlaylistOrChannelURL(rawURL string) (isPlaylist bool, companionPlaylistURL string) {
	trimmed := strings.TrimSpace(rawURL)
	u, err := url.Parse(trimmed)
	if err != nil {
		return false, ""
	}
	host := strings.ToLower(u.Hostname())
	host = strings.TrimPrefix(host, "www.")
	host = strings.TrimPrefix(host, "m.")
	p := strings.ToLower(u.Path)

	isYouTube := host == "youtube.com" || host == "youtu.be" ||
		host == "music.youtube.com" || host == "youtube-nocookie.com" ||
		strings.HasSuffix(host, ".youtube.com")
	if isYouTube {
		if p == "/playlist" || strings.HasPrefix(p, "/playlist/") {
			return true, trimmed
		}
		if strings.HasPrefix(p, "/@") || strings.HasPrefix(p, "/channel/") ||
			strings.HasPrefix(p, "/c/") || strings.HasPrefix(p, "/user/") {
			return true, trimmed
		}
		if listID := strings.TrimSpace(u.Query().Get("list")); listID != "" {
			return false, "https://www.youtube.com/playlist?list=" + url.QueryEscape(listID)
		}
		return false, ""
	}

	if host == "vimeo.com" || strings.HasSuffix(host, ".vimeo.com") {
		if strings.Contains(p, "/showcase/") || strings.Contains(p, "/album/") || strings.Contains(p, "/channels/") {
			return true, trimmed
		}
	}
	if host == "soundcloud.com" || strings.HasSuffix(host, ".soundcloud.com") {
		if strings.Contains(p, "/sets/") {
			return true, trimmed
		}
	}
	if host == "dailymotion.com" || strings.HasSuffix(host, ".dailymotion.com") {
		if strings.HasPrefix(p, "/playlist/") {
			return true, trimmed
		}
	}
	if host == "twitch.tv" || strings.HasSuffix(host, ".twitch.tv") {
		if strings.HasSuffix(strings.TrimSuffix(p, "/"), "/videos") || strings.Contains(p, "/collections/") {
			return true, trimmed
		}
	}
	return false, ""
}

// WriteNetscapeCookiesFile writes browser cookies to a temporary 0600 Netscape cookies.txt file.
// The caller is responsible for removing the returned file path when finished.
func WriteNetscapeCookiesFile(dir string, entries []BrowserCookie, rawCookieHeader string, targetURL string) (string, error) {
	if len(entries) == 0 && strings.TrimSpace(rawCookieHeader) == "" {
		return "", nil
	}

	var b strings.Builder
	b.WriteString("# Netscape HTTP Cookie File\n")
	count := 0

	if len(entries) > 0 {
		for _, c := range entries {
			name := strings.TrimSpace(c.Name)
			if name == "" {
				continue
			}
			domain := strings.TrimSpace(c.Domain)
			if domain == "" {
				continue
			}
			includeSub := "TRUE"
			if c.HostOnly || !strings.HasPrefix(domain, ".") {
				includeSub = "FALSE"
			}
			path := c.Path
			if path == "" {
				path = "/"
			}
			secure := "FALSE"
			if c.Secure {
				secure = "TRUE"
			}
			expiry := int64(c.ExpirationDate)
			if expiry < 0 {
				expiry = 0
			}
			b.WriteString(fmt.Sprintf("%s\t%s\t%s\t%s\t%d\t%s\t%s\n", domain, includeSub, path, secure, expiry, name, c.Value))
			count++
		}
	} else {
		u, err := url.Parse(strings.TrimSpace(targetURL))
		if err != nil || u.Hostname() == "" {
			return "", nil
		}
		domain := u.Hostname()
		secure := "FALSE"
		if strings.EqualFold(u.Scheme, "https") {
			secure = "TRUE"
		}
		for _, part := range strings.Split(rawCookieHeader, ";") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			kv := strings.SplitN(part, "=", 2)
			if len(kv) != 2 || strings.TrimSpace(kv[0]) == "" {
				continue
			}
			b.WriteString(fmt.Sprintf("%s\tFALSE\t/\t%s\t0\t%s\t%s\n", domain, secure, strings.TrimSpace(kv[0]), kv[1]))
			count++
		}
	}

	if count == 0 {
		return "", nil
	}

	if dir == "" {
		dir = os.TempDir()
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, "hyperidm-cookies-*.txt")
	if err != nil {
		return "", err
	}
	path := f.Name()
	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return "", err
	}
	if _, err := f.WriteString(b.String()); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return "", err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return filepath.Clean(path), nil
}

// isLoopbackURL reports whether rawURL resolves to 127.0.0.1, localhost, or ::1.
func isLoopbackURL(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "127.0.0.1" || h == "localhost" || h == "::1"
}
