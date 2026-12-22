# HyperIDM

**HyperIDM** is a standalone, high-speed multi-connection download manager for Windows and Linux built in pure Go (`CGO_ENABLED=0`), featuring dynamic file segmentation, universal video & streaming protocol capture (YouTube, HLS `.m3u8`, DASH `.mpd`, Smooth Streaming, RTMP/RTSP, and 1,000+ sites), pause/resume persistence, multi-queue scheduling, bandwidth limiting, batch and webpage link grabbing, checksum verification, and a Chrome/Edge Manifest V3 browser extension.

## Key Features

- **Dynamic Multi-Connection Acceleration**: Splits direct HTTP/HTTPS downloads into up to 32 concurrent `Range` connections with **work-stealing dynamic segmentation** — fast threads automatically split the largest remaining active segment in half (`>= 2 × 256 KB` remaining).
- **Universal Video & Streaming Protocol Support**:
  - **Native Pure-Go Concurrent HLS (`.m3u8`) Engine**: Master & media playlist parsing, quality variant selection, `#EXT-X-MAP` (fMP4) init segments, RFC 8216 `AES-128-CBC` decryption, multi-threaded segment pause/resume, and automatic lossless MP4 remuxing via FFmpeg.
  - **Video Stream Extractor (`yt-dlp` + `FFmpeg`)**: Captures YouTube (watch, shorts), TikTok, Vimeo, Twitch, X/Twitter, Instagram, Facebook, Reddit, Dailymotion, Bilibili, SoundCloud, MPEG-DASH (`.mpd`), Smooth Streaming (`.ism`), RTMP/RTSP, and embedded HTML5 players with an interactive **Quality & Format Picker** (`4K`, `1440p`, `1080p`, `720p`, `480p`, `360p`, `MP3`, `M4A`) and session cookie forwarding.
  - **Zero-Config Toolchain**: `HyperIDM-Windows-Portable.zip` pre-bundles `bin/yt-dlp.exe`, and HyperIDM automatically downloads/updates static `ffmpeg` (and `yt-dlp` if missing) in the background on demand.
- **Pause, Resume & Crash-Safe Persistence**: Saves exact per-segment byte cursors in `state.json` and writes directly via `os.File.WriteAt` into `<file>.part` (or cached `.hls/` segments) before atomic finalize.
- **Refresh Download Address**: Swap expired signed URLs, cookies, or referers on paused/failed tasks without losing already downloaded bytes.
- **Categories & Smart Filename Sanitization**: Auto-routes downloads into `Compressed`, `Documents`, `Music`, `Programs`, `Video`, and `General` folders, handles RFC 5987 `Content-Disposition` headers, sanitizes illegal Windows characters/reserved names (`CON`, `PRN`, `NUL`, etc.), and deduplicates collisions (`file (1).zip`).
- **Multi-Queue Engine, Scheduler & Speed Limiter**: Built-in `Main Queue`, `Night Queue`, and custom queues with max concurrent limits, daily scheduled start/stop windows, and a live-adjustable token-bucket speed limiter (global & per-task).
- **Batch Downloader & Site Grabber**: Expands `[01-50]`, `[a-z]`, and `*` wildcard URL patterns, imports bulk URL lists, and crawls webpages to extract and filter downloadable videos, audio, archives, documents, and images.
- **Checksum Verification, Auth & Proxy**: Automatic/on-demand SHA-256 and MD5 verification, HTTP Basic auth, custom headers/cookies/referer/User-Agent, and HTTP/HTTPS/SOCKS5 proxy support.
- **Native Windows Integration**:
  - Embedded Microsoft Edge WebView2 desktop window (`github.com/jchv/go-webview2`) with automatic Edge/Chrome `--app` fallback
  - Single-instance handoff (`HyperIDM.exe "https://..."`)
  - Safe Win32 clipboard URL monitoring (`CF_UNICODETEXT`)
  - Windows Explorer `/select` file reveal & optional Startup registry toggle
- **Chrome & Microsoft Edge Extension (`browser-extension/`, v1.1.0)**: Manifest V3 extension supporting automatic download interception, Netscape cookie jar forwarding, multi-protocol stream sniffing (`HLS`, `DASH`, `SMOOTH`, `VIDEO`, `AUDIO`), floating **`Download Video • HyperIDM`** overlay on both direct and `blob:`/MSE video players (including YouTube), right-click context menus, and one-click page video capture.

## Windows Usage & Extension Setup

1. Download the pre-built **`HyperIDM-Windows-Portable.zip`** (or standalone **`HyperIDM.exe`**) from the [GitHub Releases page](https://github.com/MO-Abdellatif07/hyperidm/releases/latest) and extract it to a permanent folder.
   *(Note: compiled binaries are not committed to the source repository — `dist/` is only created locally if you build from source with `make build-windows`.)*
2. Double-click `HyperIDM.exe` to run it.
3. To install the browser extension in Microsoft Edge or Google Chrome:
   - Navigate to `edge://extensions` or `chrome://extensions`
   - Turn on **Developer mode**
   - Click **Load unpacked** and select `browser-extension/`

## Building from Source

```bash
# Run race-enabled unit and integration tests
make test

# Cross-compile standalone Windows x64 GUI executable
make build-windows

# Build Linux binary & portable zip bundles (includes bin/yt-dlp.exe)
make all
```
