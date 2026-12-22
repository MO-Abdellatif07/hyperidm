package engine

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	ytdlpWinURL   = "https://github.com/yt-dlp/yt-dlp/releases/latest/download/yt-dlp.exe"
	ytdlpLinuxURL = "https://github.com/yt-dlp/yt-dlp/releases/latest/download/yt-dlp_linux"
	ffmpegWinURL  = "https://github.com/yt-dlp/FFmpeg-Builds/releases/download/latest/ffmpeg-master-latest-win64-gpl.zip"
	ffmpegLinURL  = "https://github.com/yt-dlp/FFmpeg-Builds/releases/download/latest/ffmpeg-master-latest-linux64-gpl.tar.xz"
)

func exeSuffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

func binSearchDirs(configDir string) []string {
	var dirs []string
	if exe, err := os.Executable(); err == nil && exe != "" {
		dirs = append(dirs, filepath.Join(filepath.Dir(exe), "bin"))
	}
	if runtime.GOOS == "windows" {
		if la := os.Getenv("LOCALAPPDATA"); la != "" {
			dirs = append(dirs, filepath.Join(la, "HyperIDM", "bin"))
		}
	}
	if configDir != "" {
		dirs = append(dirs, filepath.Join(configDir, "bin"))
	}
	return dirs
}

func writableBinDir(configDir string) string {
	if runtime.GOOS == "windows" {
		if la := os.Getenv("LOCALAPPDATA"); la != "" {
			return filepath.Join(la, "HyperIDM", "bin")
		}
	}
	if configDir != "" {
		return filepath.Join(configDir, "bin")
	}
	return filepath.Join(".", "bin")
}

// FindBinary locates a helper binary (yt-dlp, ffmpeg, ffprobe) in local HyperIDM bin folders or PATH.
func FindBinary(name string, configDir string) string {
	target := name + exeSuffix()
	for _, dir := range binSearchDirs(configDir) {
		p := filepath.Join(dir, target)
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	if p, err := exec.LookPath(target); err == nil {
		return p
	}
	if runtime.GOOS == "windows" {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	return ""
}

// GetToolchainStatus returns current availability and cached version of yt-dlp and ffmpeg.
func (m *Manager) GetToolchainStatus() ToolchainStatus {
	ytPath := FindBinary("yt-dlp", m.configDir)
	ffPath := FindBinary("ffmpeg", m.configDir)

	m.toolchainStateMu.Lock()
	installing := m.toolchainInstalling
	msg := m.toolchainMessage
	cachedPath := m.cachedYtDlpPath
	cachedVer := m.cachedYtDlpVer
	m.toolchainStateMu.Unlock()

	if ytPath != "" && (cachedPath != ytPath || cachedVer == "") {
		cmd := exec.Command(ytPath, "--version")
		configureSubprocess(cmd)
		if out, err := cmd.Output(); err == nil {
			cachedVer = strings.TrimSpace(string(out))
			m.toolchainStateMu.Lock()
			m.cachedYtDlpPath = ytPath
			m.cachedYtDlpVer = cachedVer
			m.toolchainStateMu.Unlock()
		}
	}
	if ytPath == "" {
		cachedVer = ""
	}

	return ToolchainStatus{
		YtDlpInstalled:  ytPath != "",
		YtDlpPath:       ytPath,
		YtDlpVersion:    cachedVer,
		FFmpegInstalled: ffPath != "",
		FFmpegPath:      ffPath,
		Installing:      installing,
		Message:         msg,
	}
}

func (m *Manager) setToolchainMessage(installing bool, msg string) {
	m.toolchainStateMu.Lock()
	m.toolchainInstalling = installing
	m.toolchainMessage = msg
	m.toolchainStateMu.Unlock()
	m.BroadcastEvent(Event{
		Type: "toolchain_status",
		Data: m.GetToolchainStatus(),
	})
}

// EnsureToolchain guarantees requested helper binaries exist, downloading them automatically if missing.
func (m *Manager) EnsureToolchain(ctx context.Context, needYtDlp, needFFmpeg bool, onLog func(string)) (string, string, error) {
	ytPath := FindBinary("yt-dlp", m.configDir)
	ffPath := FindBinary("ffmpeg", m.configDir)
	if (!needYtDlp || ytPath != "") && (!needFFmpeg || ffPath != "") {
		return ytPath, ffPath, nil
	}

	m.toolchainMu.Lock()
	defer m.toolchainMu.Unlock()

	// Re-check inside lock
	ytPath = FindBinary("yt-dlp", m.configDir)
	ffPath = FindBinary("ffmpeg", m.configDir)

	binDir := writableBinDir(m.configDir)
	if err := os.MkdirAll(binDir, 0755); err != nil {
		return ytPath, ffPath, fmt.Errorf("failed to create bin dir %s: %w", binDir, err)
	}

	client := m.getHTTPClient()
	logFn := func(msg string) {
		m.setToolchainMessage(true, msg)
		if onLog != nil {
			onLog(msg)
		}
	}

	if needYtDlp && ytPath == "" {
		src := ytdlpLinuxURL
		destName := "yt-dlp"
		if runtime.GOOS == "windows" {
			src = ytdlpWinURL
			destName = "yt-dlp.exe"
		}
		dest := filepath.Join(binDir, destName)
		logFn("Downloading yt-dlp video extractor...")
		if err := downloadFileAtomic(ctx, client, src, dest, 0755); err != nil {
			m.setToolchainMessage(false, "Failed to install yt-dlp: "+err.Error())
			return ytPath, ffPath, fmt.Errorf("failed to download yt-dlp: %w", err)
		}
		ytPath = dest
		logFn("Installed yt-dlp successfully.")
	}

	if needFFmpeg && ffPath == "" {
		logFn("Downloading static FFmpeg media muxer (first-time setup)...")
		if err := installFFmpeg(ctx, client, binDir); err != nil {
			m.setToolchainMessage(false, "Failed to install FFmpeg: "+err.Error())
			return ytPath, ffPath, fmt.Errorf("failed to install ffmpeg: %w", err)
		}
		ffPath = FindBinary("ffmpeg", m.configDir)
		logFn("Installed FFmpeg successfully.")
	}

	m.setToolchainMessage(false, "Video engine ready.")
	return ytPath, ffPath, nil
}

// UpdateToolchain installs missing components and updates yt-dlp in place.
func (m *Manager) UpdateToolchain(ctx context.Context) (ToolchainStatus, error) {
	ytPath, _, err := m.EnsureToolchain(ctx, true, true, nil)
	if err != nil {
		return m.GetToolchainStatus(), err
	}
	if ytPath != "" {
		m.setToolchainMessage(true, "Updating yt-dlp extractor...")
		cmd := exec.CommandContext(ctx, ytPath, "-U")
		configureSubprocess(cmd)
		out, updErr := cmd.CombinedOutput()
		if updErr != nil {
			msg := strings.TrimSpace(string(out))
			if msg == "" {
				msg = updErr.Error()
			}
			m.setToolchainMessage(false, "yt-dlp check finished: "+msg)
		} else {
			m.toolchainStateMu.Lock()
			m.cachedYtDlpVer = ""
			m.toolchainStateMu.Unlock()
			m.setToolchainMessage(false, "Video engine installed and up to date.")
		}
	}
	return m.GetToolchainStatus(), nil
}

func downloadFileAtomic(ctx context.Context, client *http.Client, rawURL, destPath string, perm os.FileMode) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", defaultUserAgent)

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("HTTP %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	}

	tmpPath := destPath + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	_ = os.Chmod(tmpPath, perm)
	return os.Rename(tmpPath, destPath)
}

func installFFmpeg(ctx context.Context, client *http.Client, binDir string) error {
	switch runtime.GOOS {
	case "windows":
		tmpZip := filepath.Join(binDir, "ffmpeg-download.zip")
		defer os.Remove(tmpZip)
		if err := downloadFileAtomic(ctx, client, ffmpegWinURL, tmpZip, 0644); err != nil {
			return err
		}
		return extractFFmpegFromZip(tmpZip, binDir)

	case "linux":
		tmpArchive := filepath.Join(binDir, "ffmpeg-download.tar.xz")
		defer os.Remove(tmpArchive)
		if err := downloadFileAtomic(ctx, client, ffmpegLinURL, tmpArchive, 0644); err != nil {
			return err
		}
		tmpExtract := filepath.Join(binDir, ".ffmpeg-extract")
		_ = os.RemoveAll(tmpExtract)
		if err := os.MkdirAll(tmpExtract, 0755); err != nil {
			return err
		}
		defer os.RemoveAll(tmpExtract)

		cmd := exec.CommandContext(ctx, "tar", "-xJf", tmpArchive, "-C", tmpExtract)
		configureSubprocess(cmd)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("tar extract failed: %v (%s)", err, strings.TrimSpace(string(out)))
		}
		found := 0
		err := filepath.Walk(tmpExtract, func(path string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() {
				return nil
			}
			base := filepath.Base(path)
			if base == "ffmpeg" || base == "ffprobe" {
				dest := filepath.Join(binDir, base)
				if err := copyFileAtomic(path, dest, 0755); err != nil {
					return err
				}
				found++
			}
			return nil
		})
		if err != nil {
			return err
		}
		if found == 0 {
			return errors.New("ffmpeg binary not found inside extracted archive")
		}
		return nil

	default:
		return fmt.Errorf("automatic FFmpeg installation is unsupported on %s; please install ffmpeg manually", runtime.GOOS)
	}
}

func extractFFmpegFromZip(zipPath, binDir string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer zr.Close()

	found := 0
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		slash := strings.ReplaceAll(f.Name, "\\", "/")
		if strings.HasSuffix(slash, "/bin/ffmpeg.exe") || strings.HasSuffix(slash, "/bin/ffprobe.exe") {
			base := filepath.Base(slash)
			dest := filepath.Join(binDir, base)
			rc, err := f.Open()
			if err != nil {
				return err
			}
			tmp := dest + ".tmp"
			out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
			if err != nil {
				_ = rc.Close()
				return err
			}
			_, copyErr := io.Copy(out, rc)
			_ = rc.Close()
			syncErr := out.Sync()
			closeErr := out.Close()
			if copyErr != nil || syncErr != nil || closeErr != nil {
				_ = os.Remove(tmp)
				if copyErr != nil {
					return copyErr
				}
				if syncErr != nil {
					return syncErr
				}
				return closeErr
			}
			if err := os.Rename(tmp, dest); err != nil {
				return err
			}
			found++
		}
	}
	if found == 0 {
		return errors.New("ffmpeg.exe not found inside downloaded zip archive")
	}
	return nil
}

func copyFileAtomic(src, dst string, perm os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	_ = os.Chmod(tmp, perm)
	return os.Rename(tmp, dst)
}
