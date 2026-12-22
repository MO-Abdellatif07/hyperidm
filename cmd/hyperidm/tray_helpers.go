package main

import (
	"fmt"
	"unicode/utf8"
)

const (
	trayCmdOpen              uint32 = 1001
	trayCmdAddURL            uint32 = 1002
	trayCmdStatusInfo        uint32 = 1003
	trayCmdPauseAll          uint32 = 1004
	trayCmdResumeAll         uint32 = 1005
	trayCmdSpeedUnlimited    uint32 = 1010
	trayCmdSpeed256K         uint32 = 1011
	trayCmdSpeed512K         uint32 = 1012
	trayCmdSpeed1M           uint32 = 1013
	trayCmdSpeed2M           uint32 = 1014
	trayCmdSpeed5M           uint32 = 1015
	trayCmdSpeed10M          uint32 = 1016
	trayCmdSpeedCustom       uint32 = 1017
	trayCmdToggleCloseToTray uint32 = 1020
	trayCmdExit              uint32 = 1099

	maxTrayTooltipRunes = 127
)

type traySpeedPreset struct {
	ID          uint32
	Label       string
	BytesPerSec int64
}

var traySpeedPresets = []traySpeedPreset{
	{ID: trayCmdSpeedUnlimited, Label: "Unlimited", BytesPerSec: 0},
	{ID: trayCmdSpeed256K, Label: "256 KB/s", BytesPerSec: 256 * 1024},
	{ID: trayCmdSpeed512K, Label: "512 KB/s", BytesPerSec: 512 * 1024},
	{ID: trayCmdSpeed1M, Label: "1 MB/s", BytesPerSec: 1024 * 1024},
	{ID: trayCmdSpeed2M, Label: "2 MB/s", BytesPerSec: 2 * 1024 * 1024},
	{ID: trayCmdSpeed5M, Label: "5 MB/s", BytesPerSec: 5 * 1024 * 1024},
	{ID: trayCmdSpeed10M, Label: "10 MB/s", BytesPerSec: 10 * 1024 * 1024},
}

func formatTraySpeed(bps int64) string {
	if bps <= 0 {
		return "0 B/s"
	}
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
	)
	switch {
	case bps >= gb:
		return fmt.Sprintf("%.2f GB/s", float64(bps)/float64(gb))
	case bps >= mb:
		return fmt.Sprintf("%.2f MB/s", float64(bps)/float64(mb))
	case bps >= kb:
		return fmt.Sprintf("%.1f KB/s", float64(bps)/float64(kb))
	default:
		return fmt.Sprintf("%d B/s", bps)
	}
}

func clampRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes])
}

func formatTrayTooltip(activeCount, queuedCount int, globalSpeedBPS int64, port int) string {
	var msg string
	switch {
	case activeCount > 0:
		msg = fmt.Sprintf("HyperIDM — %d active (%s)", activeCount, formatTraySpeed(globalSpeedBPS))
	case queuedCount > 0:
		msg = fmt.Sprintf("HyperIDM — %d queued (:%d)", queuedCount, port)
	default:
		msg = fmt.Sprintf("HyperIDM — Ready (:%d)", port)
	}
	return clampRunes(msg, maxTrayTooltipRunes)
}

func formatTrayStatusLabel(activeCount, queuedCount int, globalSpeedBPS int64, port int) string {
	switch {
	case activeCount > 0:
		return fmt.Sprintf("Active: %d • %s", activeCount, formatTraySpeed(globalSpeedBPS))
	case queuedCount > 0:
		return fmt.Sprintf("Queued: %d • Port :%d", queuedCount, port)
	default:
		return fmt.Sprintf("Idle • Listening :%d", port)
	}
}
