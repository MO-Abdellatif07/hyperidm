package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestCompareSemver(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.2.0", "1.2.0", 0},
		{"v1.2.0", "1.2.0", 0},
		{"1.1.0", "1.2.0", -1},
		{"1.2.0", "1.1.9", 1},
		{"1.2.0", "1.10.0", -1},
		{"1.2.0", "2.0.0", -1},
		{"1.2.0-beta.1", "1.2.0", -1},
		{"1.2.0", "1.2.0-rc.1", 1},
		{"1.2.0-alpha", "1.2.0-beta", -1},
		{"1.2.0+build123", "1.2.0+build456", 0},
		{"1.2", "1.2.0", 0},
	}
	for _, tc := range cases {
		if got := CompareSemver(tc.a, tc.b); got != tc.want {
			t.Fatalf("CompareSemver(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestCheckForUpdateAndAssetSelection(t *testing.T) {
	assets := []ghReleaseAsset{
		{Name: "HyperIDM-Extension.zip", Size: 100, BrowserDownloadURL: "https://example.com/ext.zip"},
		{Name: "HyperIDM.exe", Size: 200, BrowserDownloadURL: "https://example.com/app.exe"},
		{Name: "HyperIDM-Windows-Portable.zip", Size: 300, BrowserDownloadURL: "https://example.com/portable.zip"},
		{Name: "HyperIDM-Setup.exe", Size: 400, BrowserDownloadURL: "https://example.com/setup.exe"},
		{Name: "hyperidm-linux-amd64", Size: 500, BrowserDownloadURL: "https://example.com/linux"},
	}

	if got := selectBestReleaseAsset(assets, "windows"); got == nil || got.Name != "HyperIDM-Setup.exe" {
		t.Fatalf("windows asset = %+v, want HyperIDM-Setup.exe", got)
	}
	if got := selectBestReleaseAsset(assets[:3], "windows"); got == nil || got.Name != "HyperIDM-Windows-Portable.zip" {
		t.Fatalf("windows fallback asset = %+v, want HyperIDM-Windows-Portable.zip", got)
	}
	if got := selectBestReleaseAsset(assets, "linux"); got == nil || got.Name != "hyperidm-linux-amd64" {
		t.Fatalf("linux asset = %+v, want hyperidm-linux-amd64", got)
	}

	var mode string
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode {
		case "newer":
			_ = json.NewEncoder(w).Encode(ghReleaseResponse{
				TagName:     "v9.9.9",
				Name:        "HyperIDM v9.9.9",
				Body:        "New release notes",
				HTMLURL:     "https://github.com/MO-Abdellatif07/hyperidm/releases/tag/v9.9.9",
				PublishedAt: "2026-12-22T00:00:00Z",
				Assets:      assets,
			})
		case "same":
			_ = json.NewEncoder(w).Encode(ghReleaseResponse{
				TagName: "v" + AppVersion,
				Name:    "Current",
				Assets:  assets,
			})
		case "older":
			_ = json.NewEncoder(w).Encode(ghReleaseResponse{
				TagName: "v0.1.0",
				Name:    "Old",
			})
		case "404":
			http.NotFound(w, r)
		}
	}))
	defer apiSrv.Close()

	mgr, err := NewManager(filepath.Join(t.TempDir(), "cfg"))
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Shutdown()
	mgr.SetUpdateAPIURL(apiSrv.URL)

	mode = "newer"
	res, err := mgr.CheckForUpdate(context.Background())
	if err != nil {
		t.Fatalf("CheckForUpdate(newer): %v", err)
	}
	if !res.UpdateAvailable || res.LatestVersion != "9.9.9" {
		t.Fatalf("expected update available v9.9.9, got %+v", res)
	}
	if runtime.GOOS == "linux" && res.AssetName != "hyperidm-linux-amd64" {
		t.Fatalf("expected linux asset, got %q", res.AssetName)
	}
	if runtime.GOOS == "windows" && res.AssetName != "HyperIDM-Setup.exe" {
		t.Fatalf("expected windows setup asset, got %q", res.AssetName)
	}

	mode = "same"
	res, err = mgr.CheckForUpdate(context.Background())
	if err != nil || res.UpdateAvailable {
		t.Fatalf("expected no update on same version, err=%v res=%+v", err, res)
	}

	mode = "older"
	res, err = mgr.CheckForUpdate(context.Background())
	if err != nil || res.UpdateAvailable {
		t.Fatalf("expected no update on older version, err=%v res=%+v", err, res)
	}

	mode = "404"
	res, err = mgr.CheckForUpdate(context.Background())
	if err != nil || res.UpdateAvailable || res.LatestVersion != AppVersion {
		t.Fatalf("expected clean no-update on 404, err=%v res=%+v", err, res)
	}
}

func TestDownloadLatestUpdate(t *testing.T) {
	payload := bytes.Repeat([]byte("HyperIDM-Update-Binary-"), 1024)
	var apiSrv *httptest.Server
	assetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Accept-Ranges", "bytes")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	defer assetSrv.Close()

	assetName := "hyperidm-linux-amd64"
	if runtime.GOOS == "windows" {
		assetName = "HyperIDM-Setup.exe"
	}

	apiSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(ghReleaseResponse{
			TagName: "v9.0.0",
			Name:    "Release 9.0.0",
			Assets: []ghReleaseAsset{
				{
					Name:               assetName,
					Size:               int64(len(payload)),
					BrowserDownloadURL: assetSrv.URL + "/" + assetName,
				},
			},
		})
	}))
	defer apiSrv.Close()

	tmp := t.TempDir()
	mgr, err := NewManager(filepath.Join(tmp, "cfg"))
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Shutdown()

	s := mgr.Snapshot().Settings
	s.BaseDownloadDir = filepath.Join(tmp, "dl")
	mgr.UpdateSettings(s)
	mgr.SetUpdateAPIURL(apiSrv.URL)

	task, err := mgr.DownloadLatestUpdate(context.Background())
	if err != nil {
		t.Fatalf("DownloadLatestUpdate: %v", err)
	}
	done := waitForStatus(t, mgr, task.ID, StatusCompleted, 10*time.Second)

	gotBytes, err := os.ReadFile(done.TargetPath)
	if err != nil {
		t.Fatalf("read downloaded update: %v", err)
	}
	if !bytes.Equal(gotBytes, payload) {
		t.Fatalf("downloaded update mismatch: got %d bytes, want %d bytes", len(gotBytes), len(payload))
	}
}
