package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DefaultCategories returns the standard IDM download category rules.
func DefaultCategories() []CategoryRule {
	return []CategoryRule{
		{
			ID:         "compressed",
			Name:       "Compressed",
			Extensions: []string{".zip", ".rar", ".7z", ".tar", ".gz", ".bz2", ".xz", ".zst", ".tgz", ".iso", ".cab"},
			SubDir:     "Compressed",
			Icon:       "archive",
		},
		{
			ID:         "documents",
			Name:       "Documents",
			Extensions: []string{".pdf", ".doc", ".docx", ".xls", ".xlsx", ".ppt", ".pptx", ".txt", ".rtf", ".csv", ".epub", ".md", ".odt"},
			SubDir:     "Documents",
			Icon:       "file-text",
		},
		{
			ID:         "music",
			Name:       "Music",
			Extensions: []string{".mp3", ".flac", ".wav", ".aac", ".ogg", ".opus", ".m4a", ".wma", ".aiff"},
			SubDir:     "Music",
			Icon:       "music",
		},
		{
			ID:         "programs",
			Name:       "Programs",
			Extensions: []string{".exe", ".msi", ".msix", ".appx", ".dmg", ".pkg", ".deb", ".rpm", ".appimage", ".apk", ".bat", ".ps1"},
			SubDir:     "Programs",
			Icon:       "package",
		},
		{
			ID:         "video",
			Name:       "Video",
			Extensions: []string{".mp4", ".mkv", ".webm", ".avi", ".mov", ".flv", ".wmv", ".m4v", ".ts", ".m3u8", ".mpg", ".mpeg"},
			SubDir:     "Video",
			Icon:       "film",
		},
		{
			ID:         "general",
			Name:       "General",
			Extensions: []string{},
			SubDir:     "General",
			Icon:       "folder",
		},
	}
}

// DefaultMonitoredExtensions returns extensions auto-intercepted by clipboard/browser integration.
func DefaultMonitoredExtensions() []string {
	return []string{
		"zip", "rar", "7z", "tar", "gz", "xz", "bz2", "iso",
		"exe", "msi", "msix", "deb", "rpm", "dmg", "apk",
		"mp4", "mkv", "webm", "avi", "mov", "flv", "m4v",
		"mp3", "flac", "wav", "aac", "ogg", "m4a",
		"pdf", "doc", "docx", "xls", "xlsx", "ppt", "pptx", "epub",
	}
}

// DetectCategory matches a filename extension against configured CategoryRule entries.
func DetectCategory(filename string, rules []CategoryRule) CategoryRule {
	if len(rules) == 0 {
		rules = DefaultCategories()
	}
	ext := strings.ToLower(filepath.Ext(filename))
	if ext != "" {
		for _, rule := range rules {
			for _, candidate := range rule.Extensions {
				c := strings.ToLower(strings.TrimSpace(candidate))
				if !strings.HasPrefix(c, ".") {
					c = "." + c
				}
				if ext == c {
					return rule
				}
			}
		}
	}
	for _, rule := range rules {
		if strings.EqualFold(rule.ID, "general") || strings.EqualFold(rule.Name, "General") {
			return rule
		}
	}
	return rules[len(rules)-1]
}

// FindCategoryByNameOrID resolves a category string case-insensitively, falling back to General.
func FindCategoryByNameOrID(nameOrID string, rules []CategoryRule) (CategoryRule, bool) {
	if len(rules) == 0 {
		rules = DefaultCategories()
	}
	for _, rule := range rules {
		if strings.EqualFold(rule.ID, nameOrID) || strings.EqualFold(rule.Name, nameOrID) {
			return rule, true
		}
	}
	return CategoryRule{}, false
}

// ResolveSaveDir returns the absolute folder path for a category under baseDir.
func ResolveSaveDir(baseDir string, rule CategoryRule) string {
	sub := strings.TrimSpace(rule.SubDir)
	if sub == "" {
		return filepath.Clean(baseDir)
	}
	return filepath.Join(baseDir, sub)
}

var windowsReservedNames = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true,
	"COM5": true, "COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true,
	"LPT5": true, "LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// SanitizeWindowsFilename ensures a filename is valid on Windows NTFS/FAT filesystems.
func SanitizeWindowsFilename(name string) string {
	name = strings.TrimSpace(name)
	// Strip any path separators if raw path passed
	if idx := strings.LastIndexAny(name, `/\`); idx >= 0 {
		name = name[idx+1:]
	}

	var b strings.Builder
	b.Grow(len(name))
	for _, r := range name {
		if r < 32 {
			b.WriteRune('_')
			continue
		}
		switch r {
		case '<', '>', ':', '"', '/', '\\', '|', '?', '*':
			b.WriteRune('_')
		default:
			b.WriteRune(r)
		}
	}

	cleaned := strings.TrimSpace(b.String())
	cleaned = strings.TrimRight(cleaned, ". ")
	if cleaned == "" || cleaned == "." || cleaned == ".." {
		return "download.bin"
	}

	ext := filepath.Ext(cleaned)
	stem := strings.TrimSuffix(cleaned, ext)
	if windowsReservedNames[strings.ToUpper(stem)] {
		cleaned = "_" + cleaned
	}
	if len(cleaned) > 200 {
		if len(ext) < 20 {
			cleaned = cleaned[:200-len(ext)] + ext
		} else {
			cleaned = cleaned[:200]
		}
	}
	return cleaned
}

// DeduplicatePath checks both target file and target.part in dir, appending (1), (2), ... if needed.
func DeduplicatePath(dir, filename string) (string, string) {
	filename = SanitizeWindowsFilename(filename)
	ext := filepath.Ext(filename)
	stem := strings.TrimSuffix(filename, ext)

	candidate := filename
	for i := 1; ; i++ {
		full := filepath.Join(dir, candidate)
		part := full + ".part"
		_, errFull := os.Stat(full)
		_, errPart := os.Stat(part)
		if os.IsNotExist(errFull) && os.IsNotExist(errPart) {
			return candidate, full
		}
		candidate = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		if i > 9999 {
			return candidate, filepath.Join(dir, candidate)
		}
	}
}
