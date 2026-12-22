package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// DefaultSettings builds sensible defaults for Windows and Linux environments.
func DefaultSettings(configDir string) Settings {
	baseDownload := filepath.Join(configDir, "Downloads")
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		baseDownload = filepath.Join(home, "Downloads", "HyperIDM")
	}

	return Settings{
		BaseDownloadDir:           baseDownload,
		DefaultConnections:        8,
		GlobalSpeedLimitBPS:       512 * 1024, // 512 KB/s default cap when limiter is toggled on
		SpeedLimitEnabled:         false,
		ProxyURL:                  "",
		DefaultUserAgent:          defaultUserAgent,
		ClipboardMonitor:          true,
		AutoCaptureExt:            true,
		AutoShowDialogOnIntercept: true,
		MinInterceptSizeKB:        0,
		MonitoredExtensions:       DefaultMonitoredExtensions(),
		AutoResumeOnStartup:       false,
		LaunchOnWindowsStartup:    false,
		CloseToTray:               true,
		AutoCheckUpdates:          true,
		Theme:                     "dark",
		Port:                      16888,
		Categories:                DefaultCategories(),
	}
}

func loadState(path string) (*PersistedState, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var st PersistedState
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

func saveStateAtomic(path string, st *PersistedState) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmpPath := path + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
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
	return os.Rename(tmpPath, path)
}
