package main

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTrayHelpersFormattingAndBounds(t *testing.T) {
	cases := []struct {
		name   string
		active int
		queued int
		speed  int64
		port   int
		want   string
	}{
		{"idle", 0, 0, 0, 16888, "HyperIDM — Ready (:16888)"},
		{"queued", 0, 3, 0, 16888, "HyperIDM — 3 queued (:16888)"},
		{"active_mb", 2, 1, 5 * 1024 * 1024, 16888, "HyperIDM — 2 active (5.00 MB/s)"},
		{"active_kb", 1, 0, 256 * 1024, 16888, "HyperIDM — 1 active (256.0 KB/s)"},
		{"active_b", 1, 0, 512, 16888, "HyperIDM — 1 active (512 B/s)"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := formatTrayTooltip(tc.active, tc.queued, tc.speed, tc.port)
			if got != tc.want {
				t.Fatalf("formatTrayTooltip() = %q, want %q", got, tc.want)
			}
			if utf8.RuneCountInString(got) > maxTrayTooltipRunes {
				t.Fatalf("tooltip exceeds max runes: %d > %d", utf8.RuneCountInString(got), maxTrayTooltipRunes)
			}
		})
	}

	clamped := clampRunes(strings.Repeat("é", 200), maxTrayTooltipRunes)
	if utf8.RuneCountInString(clamped) != maxTrayTooltipRunes {
		t.Fatalf("clampRunes() len = %d, want %d", utf8.RuneCountInString(clamped), maxTrayTooltipRunes)
	}

	if got := formatTrayStatusLabel(0, 0, 0, 16888); got != "Idle • Listening :16888" {
		t.Fatalf("idle status label = %q", got)
	}
	if got := formatTrayStatusLabel(0, 4, 0, 16888); got != "Queued: 4 • Port :16888" {
		t.Fatalf("queued status label = %q", got)
	}
	if got := formatTrayStatusLabel(2, 1, 2*1024*1024, 16888); got != "Active: 2 • 2.00 MB/s" {
		t.Fatalf("active status label = %q", got)
	}
}

func TestTraySpeedPresetsUnique(t *testing.T) {
	if len(traySpeedPresets) < 2 {
		t.Fatalf("expected multiple speed presets, got %d", len(traySpeedPresets))
	}
	seenIDs := make(map[uint32]bool)
	seenRates := make(map[int64]bool)
	for _, p := range traySpeedPresets {
		if seenIDs[p.ID] {
			t.Fatalf("duplicate tray speed preset ID %d", p.ID)
		}
		if seenRates[p.BytesPerSec] {
			t.Fatalf("duplicate tray speed preset rate %d", p.BytesPerSec)
		}
		seenIDs[p.ID] = true
		seenRates[p.BytesPerSec] = true
	}
	if !seenRates[0] {
		t.Fatalf("expected Unlimited (0 B/s) speed preset")
	}
	if !seenRates[10*1024*1024] {
		t.Fatalf("expected 10 MB/s speed preset")
	}
}
