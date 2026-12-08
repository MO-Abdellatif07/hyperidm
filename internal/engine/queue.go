package engine

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// DefaultQueues creates the built-in Main Queue and Night Queue.
func DefaultQueues() []*QueueConfig {
	return []*QueueConfig{
		{
			ID:              "main",
			Name:            "Main Queue",
			MaxConcurrent:   4,
			Running:         false,
			ScheduleEnabled: false,
			StartTime:       "09:00",
			StopTime:        "18:00",
			DaysOfWeek:      []int{0, 1, 2, 3, 4, 5, 6},
			RetryLimit:      3,
			AutoStopAtEnd:   false,
		},
		{
			ID:              "night",
			Name:            "Night Queue",
			MaxConcurrent:   2,
			Running:         false,
			ScheduleEnabled: false,
			StartTime:       "01:00",
			StopTime:        "06:00",
			DaysOfWeek:      []int{0, 1, 2, 3, 4, 5, 6},
			RetryLimit:      5,
			AutoStopAtEnd:   true,
		},
	}
}

func parseHHMM(s string) (int, error) {
	parts := strings.Split(strings.TrimSpace(s), ":")
	if len(parts) != 2 {
		return 0, fmt.Errorf("invalid time %q", s)
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, fmt.Errorf("invalid time %q", s)
	}
	return h*60 + m, nil
}

func containsWeekday(days []int, wd time.Weekday) bool {
	if len(days) == 0 {
		return true
	}
	target := int(wd)
	for _, d := range days {
		if d == target {
			return true
		}
	}
	return false
}

// isWithinScheduleWindow evaluates whether a queue's daily start/stop window is active at now.
func isWithinScheduleWindow(q *QueueConfig, now time.Time) bool {
	if q == nil || !q.ScheduleEnabled {
		return false
	}
	startMin, err1 := parseHHMM(q.StartTime)
	stopMin, err2 := parseHHMM(q.StopTime)
	if err1 != nil || err2 != nil {
		return false
	}

	curMin := now.Hour()*60 + now.Minute()
	if startMin == stopMin {
		return containsWeekday(q.DaysOfWeek, now.Weekday())
	}
	if startMin < stopMin {
		return containsWeekday(q.DaysOfWeek, now.Weekday()) && curMin >= startMin && curMin < stopMin
	}
	// Overnight window (e.g., 23:00 -> 06:00)
	if curMin >= startMin {
		return containsWeekday(q.DaysOfWeek, now.Weekday())
	}
	if curMin < stopMin {
		yesterday := now.AddDate(0, 0, -1).Weekday()
		return containsWeekday(q.DaysOfWeek, yesterday)
	}
	return false
}
