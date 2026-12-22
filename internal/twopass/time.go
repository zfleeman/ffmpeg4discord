package twopass

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// SecondsFromTSString converts "HH:MM:SS", "MM:SS", or plain seconds (with optional decimals) into seconds.
func SecondsFromTSString(ts string) (float64, error) {
	trimmed := strings.TrimSpace(ts)
	if trimmed == "" {
		return 0, invalidTimeError(ts)
	}
	parts := strings.Split(trimmed, ":")
	if len(parts) < 1 || len(parts) > 3 {
		return 0, invalidTimeError(ts)
	}

	seconds := 0.0
	for _, part := range parts {
		if part == "" {
			return 0, invalidTimeError(ts)
		}
		n, err := strconv.ParseFloat(part, 64)
		if err != nil || n < 0 || math.IsNaN(n) || math.IsInf(n, 0) {
			return 0, invalidTimeError(ts)
		}
		seconds = seconds*60 + n
	}
	return seconds, nil
}

// ParseTime converts a timestamp, plain seconds, or percentage of duration into seconds.
func ParseTime(value string, duration float64) (float64, error) {
	if !strings.HasSuffix(value, "%") {
		return SecondsFromTSString(value)
	}

	pctStr := strings.TrimSuffix(value, "%")
	pct, err := strconv.ParseFloat(pctStr, 64)
	if err != nil || math.IsNaN(pct) || math.IsInf(pct, 0) {
		return 0, &SettingError{
			Msg: fmt.Sprintf("Invalid percentage '%s'. Use a number followed by %%, e.g. 75%%.", value),
		}
	}
	if pct < 0 || pct > 100 {
		return 0, &SettingError{
			Msg: fmt.Sprintf("Invalid percentage '%s'. It must be between 0%% and 100%%.", value),
		}
	}

	// Round to whole milliseconds, matching the timestamps passed to FFmpeg.
	return math.Round(duration*pct/100*1000) / 1000, nil
}

// SecondsToTimestamp formats seconds as "HH:MM:SS", appending ".mmm" when milliseconds are non-zero.
func SecondsToTimestamp(seconds float64) string {
	ms := int64(math.Round(seconds * 1000))
	hours := ms / 3_600_000
	ms %= 3_600_000
	minutes := ms / 60_000
	ms %= 60_000
	secs := ms / 1000
	ms %= 1000

	if ms > 0 {
		return fmt.Sprintf("%02d:%02d:%02d.%03d", hours, minutes, secs, ms)
	}
	return fmt.Sprintf("%02d:%02d:%02d", hours, minutes, secs)
}

func invalidTimeError(ts string) error {
	return &SettingError{
		Msg: fmt.Sprintf("Invalid time '%s'. Use HH:MM:SS, MM:SS, or seconds, e.g. 00:01:30.250 or 90.25.", ts),
	}
}
