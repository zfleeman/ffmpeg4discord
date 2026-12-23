package main

import (
	"testing"
	"time"
)

func TestParseProbe(t *testing.T) {
	probe := `{
		"program_version": {"version": "9.0.2", "configuration": "--enable-gpl"},
		"format": {"duration": "90.316567", "size": "10485760"},
		"streams": [
			{"codec_type": "video", "width": 1920, "height": 1080, "r_frame_rate": "60000/1001"},
			{"codec_type": "video", "width": 600, "height": 600, "r_frame_rate": "0/0"},
			{"codec_type": "audio", "bit_rate": "196897", "tags": {"title": "Game"}},
			{"codec_type": "audio"},
			{"codec_type": "data"}
		]
	}`
	v, err := parseProbe("clip.mp4", []byte(probe))
	if err != nil {
		t.Fatal(err)
	}
	if v.width != 1920 || v.height != 1080 || v.fps != 60 {
		t.Errorf("got %dx%d at %d fps, want 1920x1080 at 60 from the first video stream, not the cover art", v.width, v.height, v.fps)
	}
	if v.duration.Round(time.Microsecond) != 90316567*time.Microsecond || v.sizeMiB != 10 {
		t.Errorf("got %s and %g MiB, want 1m30.316567s and 10 MiB", v.duration, v.sizeMiB)
	}
	if len(v.audio) != 2 || v.audio[0].Title != "Game" || v.audio[0].Kbps != 196.897 || v.audio[1].Kbps != 0 {
		t.Errorf("unexpected audio tracks %+v", v.audio)
	}
}

func TestParseProbeRejectsFilesItCannotUse(t *testing.T) {
	for name, probe := range map[string]string{
		"not JSON":    `oops`,
		"image":       `{"format": {"size": "100"}, "streams": [{"codec_type": "video", "width": 10, "height": 10}]}`,
		"only audio":  `{"format": {"duration": "10", "size": "100"}, "streams": [{"codec_type": "audio"}]}`,
		"no contents": `{}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseProbe("clip.mp4", []byte(probe)); err == nil {
				t.Error("got no error")
			}
		})
	}
}

func TestParseTime(t *testing.T) {
	const length = 200 * time.Second
	for text, want := range map[string]time.Duration{
		"01:02:03":     time.Hour + 2*time.Minute + 3*time.Second,
		"01:30.250":    90*time.Second + 250*time.Millisecond,
		"90":           90 * time.Second,
		" 5.5 ":        5500 * time.Millisecond,
		"0%":           0,
		"12.5%":        25 * time.Second,
		"100%":         length,
		"99:99:99":     99*time.Hour + 99*time.Minute + 99*time.Second,
		"0.0000000001": 0,
	} {
		if got, err := parseTime(text, length); err != nil || got != want {
			t.Errorf("parseTime(%q) = %v, %v, want %v", text, got, err, want)
		}
	}
	for _, text := range []string{"", ":", "1:", "nan", "1e300", "-1", "%", "-1%", "nan%", "1:2:3:4"} {
		if got, err := parseTime(text, length); err == nil {
			t.Errorf("parseTime(%q) = %v, want an error", text, got)
		}
	}
}

func TestTimestamp(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0:                                    "00:00:00",
		90 * time.Second:                     "00:01:30",
		1999999 * time.Microsecond:           "00:00:02", // rounds up without becoming "00:00:01.1000"
		10*time.Second + 50*time.Millisecond: "00:00:10.050",
		100*time.Hour + 59*time.Minute + 59*time.Second: "100:59:59",
	} {
		if got := timestamp(d); got != want {
			t.Errorf("timestamp(%v) = %s, want %s", d, got, want)
		}
	}
}

func TestMajorVersion(t *testing.T) {
	for version, want := range map[string]int{
		"9.0.1": 9, "n7.1": 7, "4.4.2-0ubuntu0.22.04.1": 4, "10.0": 10, "9.0.1-essentials_build-www.gyan.dev": 9, "8": 8,
	} {
		if got, ok := (ffmpegBuild{version: version}).majorVersion(); !ok || got != want {
			t.Errorf("%q: got %d, %v, want %d", version, got, ok, want)
		}
	}
	for _, nightly := range []string{"N-119043-g1234567", "2026-12-01-git-0fdb5829e3-full_build", ""} {
		if major, ok := (ffmpegBuild{version: nightly}).majorVersion(); ok {
			t.Errorf("%q: got version %d, want none", nightly, major)
		}
	}
}
