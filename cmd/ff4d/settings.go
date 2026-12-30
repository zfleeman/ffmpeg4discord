package main

import (
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// settings is what the user asked for. The command line builds one from its flags, and the web UI from its form.
type settings struct {
	targetMiB     float64
	output        string  // the output file, or a folder to save a generated file name in
	from, to      string  // a timestamp, seconds, or a percentage, e.g. "00:00:10.5", "90", or "75%". Both can be empty.
	filenameTimes bool    // read the times from the file name instead, e.g. "000010-000030.mp4"
	audioKbps     float64 // 0 means the video's own audio bitrate
	codec         string  // a name from the codecs list
	crop          string  // x offset, y offset, width, and height, e.g. "255x0x1410x1080"
	resolution    string  // width and height, a height, or a percentage of the height, e.g. "1280x720", "720", or "50%"
	frameRate     int     // 0 keeps the video's own frame rate
	noAudio       bool
	mix           bool  // mix the audio tracks into one
	mixNormalize  bool  // even out the volume while mixing
	tracks        []int // the audio tracks to use, counting from 0. Empty means all of them.
	mono          bool  // mix the channels into one
	verbose       bool  // show ffmpeg's detailed logging
}

// clip is the part of the video to keep.
type clip struct {
	start, end time.Duration
}

func (c clip) length() time.Duration { return c.end - c.start }

// fileNameTimes matches names that start with HHMMSS, or HHMMSS-HHMMSS.
var fileNameTimes = regexp.MustCompile(`^(\d\d)(\d\d)(\d\d)(?:.(\d\d)(\d\d)(\d\d))?`)

// clip works out where the clip starts and ends. Without any times, it's the whole video.
func (s settings) clip(v *video) (clip, error) {
	from, to := s.from, s.to
	if s.filenameTimes {
		from, to = "", ""
		if m := fileNameTimes.FindStringSubmatch(filepath.Base(v.path)); m != nil {
			from = strings.Join(m[1:4], ":")
			if m[4] != "" {
				to = strings.Join(m[4:7], ":")
			}
		}
	}

	c := clip{start: 0, end: v.duration}
	var startErr, endErr error
	if from != "" {
		c.start, startErr = parseTime(from, v.duration)
	}
	if to != "" {
		c.end, endErr = parseTime(to, v.duration)
	}
	if err := errors.Join(startErr, endErr); err != nil {
		return clip{}, err
	}
	// The bitrate comes from the clip's length, so an end time past the video's end would make the output too small
	c.end = min(c.end, v.duration)
	if c.end <= c.start {
		return clip{}, fmt.Errorf("Time Paradox?\n\n"+
			"Something is wrong with your clipping times. Use this information to further diagnose the problem:\n\n"+
			"- Your video is %s long\n"+
			"- Your clipping times are %s to %s",
			timestamp(v.duration), timestamp(c.start), timestamp(c.end))
	}
	return c, nil
}

// parseTime reads "HH:MM:SS", "MM:SS", seconds, or a percentage of the video, e.g. "00:01:30.250", "90", or "75%".
func parseTime(text string, videoLength time.Duration) (time.Duration, error) {
	text = strings.TrimSpace(text)
	if number, isPercent := strings.CutSuffix(text, "%"); isPercent {
		percent, err := parseNumber(number)
		if err != nil {
			return 0, fmt.Errorf("invalid percentage %q: use a number followed by %%, e.g. 75%%", text)
		}
		if percent < 0 || percent > 100 {
			return 0, fmt.Errorf("invalid percentage %q: it must be between 0%% and 100%%", text)
		}
		return time.Duration(float64(videoLength) * percent / 100).Round(time.Millisecond), nil
	}

	invalid := fmt.Errorf("invalid time %q: use HH:MM:SS, MM:SS, or seconds, e.g. 00:01:30.250 or 90.25", text)
	parts := strings.Split(text, ":")
	if len(parts) > 3 {
		return 0, invalid
	}
	seconds := 0.0
	for _, part := range parts {
		number, err := parseNumber(part)
		if err != nil || number < 0 {
			return 0, invalid
		}
		seconds = seconds*60 + number
	}
	// A time.Duration holds about 292 years, and a larger number would wrap around to a negative time
	if seconds > math.MaxInt64/float64(time.Second) {
		return 0, invalid
	}
	return time.Duration(seconds * float64(time.Second)), nil
}

// parseNumber is strconv.ParseFloat without "NaN" and "Inf", which aren't useful settings.
func parseNumber(text string) (float64, error) {
	number, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
	if err == nil && (math.IsNaN(number) || math.IsInf(number, 0)) {
		err = strconv.ErrRange
	}
	return number, err
}

// timestamp formats a time as "HH:MM:SS", adding ".mmm" when there are milliseconds.
func timestamp(d time.Duration) string {
	ms := d.Round(time.Millisecond).Milliseconds()
	text := fmt.Sprintf("%02d:%02d:%02d", ms/3_600_000, ms/60_000%60, ms/1000%60)
	if ms%1000 != 0 {
		text += fmt.Sprintf(".%03d", ms%1000)
	}
	return text
}

// cropArea is a parsed Crop setting, in pixels.
type cropArea struct {
	x, y, width, height int
}

var cropPattern = regexp.MustCompile(`^(\d+)x(\d+)x(\d+)x(\d+)$`)

// parseCrop reads "XxYxWIDTHxHEIGHT".
func parseCrop(text string) (cropArea, error) {
	numbers, err := matchInts(cropPattern, text)
	if err != nil {
		return cropArea{}, fmt.Errorf("invalid crop (-x) %q: use four numbers joined by x (x offset, y offset, width, "+
			"height), e.g. 255x0x1410x1080", text)
	}
	crop := cropArea{x: numbers[0], y: numbers[1], width: numbers[2], height: numbers[3]}
	if crop.width == 0 || crop.height == 0 {
		return cropArea{}, fmt.Errorf("the crop (-x) %s is empty: its width and height, the last two numbers, "+
			"must be above 0", text)
	}
	return crop, nil
}

// keepRatio is the width that tells ffmpeg's scale filter to keep the aspect ratio, with an even width.
const keepRatio = -2

var (
	sizePattern    = regexp.MustCompile(`^(\d+)x(\d+)$`)
	heightPattern  = regexp.MustCompile(`^(\d+)$`)
	percentPattern = regexp.MustCompile(`^(\d+(?:\.\d+)?)%$`)
)

// parseResolution reads "1280x720", "720", or "50%" and returns the size for ffmpeg's scale filter. A percentage is
// of sourceHeight.
func parseResolution(text string, sourceHeight int) (width, height int, err error) {
	if size, err := matchInts(sizePattern, text); err == nil && size[0] > 0 && size[1] > 0 {
		return size[0], size[1], nil
	}
	if size, err := matchInts(heightPattern, text); err == nil && size[0] > 0 {
		return keepRatio, size[0], nil
	}
	if m := percentPattern.FindStringSubmatch(text); m != nil {
		if percent, err := parseNumber(m[1]); err == nil && percent > 0 {
			// Round to an even number, which most encoders need
			half := math.RoundToEven(float64(sourceHeight) * percent / 200)
			return keepRatio, max(2, int(half)*2), nil
		}
	}
	return 0, 0, fmt.Errorf("invalid resolution (-r) %q: use width x height, a height, or a percentage of the height, "+
		"e.g. 1280x720, 720, or 50%%", text)
}

// matchInts returns the whole numbers a pattern's groups matched in text.
func matchInts(pattern *regexp.Regexp, text string) ([]int, error) {
	m := pattern.FindStringSubmatch(text)
	if m == nil {
		return nil, errors.New("no match")
	}
	numbers := make([]int, len(m)-1)
	for i, group := range m[1:] {
		number, err := strconv.Atoi(group)
		if err != nil { // too large for an int
			return nil, err
		}
		numbers[i] = number
	}
	return numbers, nil
}
