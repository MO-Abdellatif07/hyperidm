package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	maxReleaseNotesChars = 2000
	updateInitialDelay   = 8 * time.Second
	updatePollInterval   = 12 * time.Hour
)

type ghReleaseAsset struct {
	Name               string `json:"name"`
	Size               int64  `json:"size"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

type ghReleaseResponse struct {
	TagName     string           `json:"tag_name"`
	Name        string           `json:"name"`
	Body        string           `json:"body"`
	HTMLURL     string           `json:"html_url"`
	PublishedAt string           `json:"published_at"`
	Draft       bool             `json:"draft"`
	Prerelease  bool             `json:"prerelease"`
	Assets      []ghReleaseAsset `json:"assets"`
}

// CompareSemver compares two semantic version strings (optional leading "v", "+build", "-prerelease").
// It returns -1 if a < b, 0 if a == b, and 1 if a > b.
func CompareSemver(a, b string) int {
	aNums, aPre := parseSemverParts(a)
	bNums, bPre := parseSemverParts(b)

	for i := 0; i < 3; i++ {
		if aNums[i] < bNums[i] {
			return -1
		}
		if aNums[i] > bNums[i] {
			return 1
		}
	}

	if aPre == bPre {
		return 0
	}
	if aPre == "" {
		return 1
	}
	if bPre == "" {
		return -1
	}
	if aPre < bPre {
		return -1
	}
	return 1
}

func parseSemverParts(raw string) ([3]int, string) {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "v") || strings.HasPrefix(s, "V") {
		s = s[1:]
	}
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	pre := ""
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		pre = s[idx+1:]
		s = s[:idx]
	}
	var nums [3]int
	parts := strings.Split(s, ".")
	for i := 0; i < 3 && i < len(parts); i++ {
		if n, err := strconv.Atoi(strings.TrimSpace(parts[i])); err == nil && n >= 0 {
			nums[i] = n
		}
	}
	return nums, pre
}

func selectBestReleaseAsset(assets []ghReleaseAsset, goos string) *ghReleaseAsset {
	if len(assets) == 0 {
		return nil
	}

	var priorities []string
	switch goos {
	case "windows":
		priorities = []string{
			"hyperidm-setup.exe",
			"hyperidm-windows-portable.zip",
			"hyperidm.exe",
		}
	case "linux":
		priorities = []string{
			"hyperidm-linux-amd64",
		}
	}

	for _, want := range priorities {
		for i := range assets {
			name := strings.ToLower(strings.TrimSpace(assets[i].Name))
			if name == want || strings.HasSuffix(name, want) {
				return &assets[i]
			}
		}
	}

	for i := range assets {
		name := strings.ToLower(strings.TrimSpace(assets[i].Name))
		if name != "hyperidm-extension.zip" && !strings.HasSuffix(name, "extension.zip") {
			return &assets[i]
		}
	}
	return &assets[0]
}

// SetUpdateAPIURL overrides the GitHub Releases API endpoint (used for testing).
func (m *Manager) SetUpdateAPIURL(u string) {
	m.updateMu.Lock()
	m.updateAPIURL = strings.TrimSpace(u)
	m.updateMu.Unlock()
}

// GetCachedUpdateStatus returns the most recent update check result, or a baseline record if never checked.
func (m *Manager) GetCachedUpdateStatus() UpdateCheckResult {
	m.updateMu.RLock()
	defer m.updateMu.RUnlock()
	if m.lastUpdate != nil {
		return *m.lastUpdate
	}
	return UpdateCheckResult{
		CurrentVersion: AppVersion,
	}
}

// CheckForUpdate queries the GitHub Releases API and updates cached status.
func (m *Manager) CheckForUpdate(ctx context.Context) (*UpdateCheckResult, error) {
	m.updateMu.RLock()
	apiURL := m.updateAPIURL
	m.updateMu.RUnlock()
	if apiURL == "" {
		apiURL = fmt.Sprintf("https://api.github.com/repos/%s/releases/latest", GitHubRepo)
	}

	reqCtx := ctx
	var cancel context.CancelFunc
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 15*time.Second {
		reqCtx, cancel = context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
	}

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, apiURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "HyperIDM/"+AppVersion)

	resp, err := m.getHTTPClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("update check request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		res := &UpdateCheckResult{
			CurrentVersion:  AppVersion,
			LatestVersion:   AppVersion,
			UpdateAvailable: false,
			CheckedAt:       time.Now(),
		}
		m.storeAndBroadcastUpdate(res)
		cp := *res
		return &cp, nil
	}
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
		return nil, fmt.Errorf("update check rate limited by GitHub (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		msg := strings.TrimSpace(string(body))
		if msg != "" {
			return nil, fmt.Errorf("update check failed (HTTP %d): %s", resp.StatusCode, msg)
		}
		return nil, fmt.Errorf("update check failed (HTTP %d)", resp.StatusCode)
	}

	var rel ghReleaseResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2*1024*1024)).Decode(&rel); err != nil {
		return nil, fmt.Errorf("failed to parse release metadata: %w", err)
	}

	latestVer := strings.TrimSpace(rel.TagName)
	latestVer = strings.TrimPrefix(strings.TrimPrefix(latestVer, "v"), "V")
	if latestVer == "" {
		latestVer = AppVersion
	}

	notes := strings.TrimSpace(rel.Body)
	if len(notes) > maxReleaseNotesChars {
		runes := []rune(notes)
		if len(runes) > maxReleaseNotesChars {
			notes = string(runes[:maxReleaseNotesChars]) + "..."
		}
	}

	res := &UpdateCheckResult{
		CurrentVersion:  AppVersion,
		LatestVersion:   latestVer,
		UpdateAvailable: !rel.Draft && CompareSemver(AppVersion, latestVer) < 0,
		ReleaseName:     strings.TrimSpace(rel.Name),
		ReleaseNotes:    notes,
		ReleaseURL:      strings.TrimSpace(rel.HTMLURL),
		PublishedAt:     strings.TrimSpace(rel.PublishedAt),
		CheckedAt:       time.Now(),
	}

	if asset := selectBestReleaseAsset(rel.Assets, runtime.GOOS); asset != nil {
		res.AssetName = asset.Name
		res.AssetURL = asset.BrowserDownloadURL
		res.AssetSize = asset.Size
	}

	m.storeAndBroadcastUpdate(res)
	cp := *res
	return &cp, nil
}

func (m *Manager) storeAndBroadcastUpdate(res *UpdateCheckResult) {
	cp := *res
	m.updateMu.Lock()
	m.lastUpdate = &cp
	m.updateMu.Unlock()
	m.BroadcastEvent(Event{Type: "update_status", Data: cp})
}

// DownloadLatestUpdate queues and starts downloading the platform-appropriate release asset.
func (m *Manager) DownloadLatestUpdate(ctx context.Context) (*DownloadTask, error) {
	cached := m.GetCachedUpdateStatus()
	res := &cached
	if res.AssetURL == "" {
		checked, err := m.CheckForUpdate(ctx)
		if err != nil {
			return nil, err
		}
		res = checked
	}
	if strings.TrimSpace(res.AssetURL) == "" {
		return nil, errors.New("no downloadable release asset found for this platform")
	}

	startNow := true
	return m.AddDownload(ctx, AddDownloadRequest{
		URL:      res.AssetURL,
		FileName: res.AssetName,
		Category: "Programs",
		StartNow: &startNow,
	})
}

// StartAutoUpdateChecker launches a tracked background loop that periodically checks for updates when enabled.
func (m *Manager) StartAutoUpdateChecker() {
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()

		timer := time.NewTimer(updateInitialDelay)
		defer timer.Stop()

		select {
		case <-m.rootCtx.Done():
			return
		case <-timer.C:
		}

		if m.getSettingsSnapshot().AutoCheckUpdates {
			_, _ = m.CheckForUpdate(m.rootCtx)
		}

		ticker := time.NewTicker(updatePollInterval)
		defer ticker.Stop()

		for {
			select {
			case <-m.rootCtx.Done():
				return
			case <-ticker.C:
				if m.getSettingsSnapshot().AutoCheckUpdates {
					_, _ = m.CheckForUpdate(m.rootCtx)
				}
			}
		}
	}()
}
