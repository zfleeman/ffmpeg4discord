package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// baselineSettings are the Python version's names for the settings.
type baselineSettings struct {
	TargetFilesize float64 `json:"target_filesize"`
	Output         string  `json:"output"`
	Start          string  `json:"start"`
	End            string  `json:"end"`
	FilenameTimes  bool    `json:"filename_times"`
	AudioBr        float64 `json:"audio_br"`
	Codec          string  `json:"codec"`
	Crop           string  `json:"crop"`
	Resolution     string  `json:"resolution"`
	Framerate      int     `json:"framerate"`
	NoAudio        bool    `json:"no_audio"`
	Amix           bool    `json:"amix"`
	AmixNormalize  bool    `json:"amix_normalize"`
	Astreams       []int   `json:"astreams"`
}

// planFor builds the Go version's plan for a baseline case.
func planFor(t *testing.T, videos map[string]json.RawMessage, c baselineCase) (*plan, error) {
	t.Helper()
	video, err := parseProbe(c.File, videos[c.Video])
	if err != nil {
		t.Fatal(err)
	}
	video.FFmpeg = FFmpegBuild{Version: c.FFmpeg, Configuration: c.Configuration}

	old := baselineSettings{Codec: "x264"}
	if err := json.Unmarshal(c.Settings, &old); err != nil {
		t.Fatal(err)
	}
	return newPlan(video, Settings{
		TargetMiB: old.TargetFilesize, Output: old.Output, From: old.Start, To: old.End, FilenameTimes: old.FilenameTimes,
		AudioKbps: old.AudioBr, Codec: old.Codec, Crop: old.Crop, Resolution: old.Resolution, FrameRate: old.Framerate,
		NoAudio: old.NoAudio, Mix: old.Amix, MixNormalize: old.AmixNormalize, Tracks: old.Astreams,
	})
}

// TestCommandsMatchBaseline checks that the Go version asks ffmpeg for the same things the Python version did.
func TestCommandsMatchBaseline(t *testing.T) {
	videos, cases := loadBaseline(t)
	for name, c := range cases {
		if c.Error != "" {
			continue
		}
		t.Run(name, func(t *testing.T) {
			p, err := planFor(t, videos, c)
			if err != nil {
				t.Fatal(err)
			}
			passes, err := p.passes(p.settings.TargetMiB, "")
			if err != nil {
				t.Fatal(err)
			}

			want := c.Commands
			if name == "audio/no audio in the video, bitrate from the video" {
				// A bug in the Python version: "-b:a" has no value here, so ffmpeg fails. It should do the same as
				// this case, where the bitrate is given.
				want = cases["audio/no audio in the video"].Commands
			}
			if len(passes) != len(want) {
				t.Fatalf("got %d passes, want %d", len(passes), len(want))
			}
			for i := range passes {
				got, want := parseCommand(t, passes[i].args), parseCommand(t, want[i][1:]) // [1:] skips "ffmpeg"
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%s pass\n got %+v\nwant %+v", passes[i].name, got, want)
				}
			}
		})
	}
}

func TestBadSettingsAreRejected(t *testing.T) {
	videos, cases := loadBaseline(t)
	for name, c := range cases {
		if c.Error == "" {
			continue
		}
		t.Run(name, func(t *testing.T) {
			_, err := planFor(t, videos, c)
			if err == nil {
				t.Fatalf("got no error, want something like: %s", c.Error)
			}
			t.Log(err)
		})
	}
}

// command is an ffmpeg command with the differences that don't matter taken out.
type command struct {
	input   []string            // what comes before the input file, plus the file. The order matters here.
	options map[string][]string // everything else. The order only matters for a repeated option, like -map.
	filters []string
	output  string
}

func parseCommand(t *testing.T, args []string) command {
	t.Helper()
	c := command{options: map[string][]string{}}
	for i := 0; i < len(args); i++ {
		option := args[i]
		if !strings.HasPrefix(option, "-") {
			if c.output != "" {
				t.Fatalf("two output files, %q and %q, in %q", c.output, option, args)
			}
			c.output = filepath.Base(option)
			if option == "pipe:" { // the Python version throws the first pass away by reading it and ignoring it
				c.output = filepath.Base(os.DevNull)
			}
			continue
		}
		i++
		value := args[i]
		switch option {
		case "-ss", "-to", "-i":
			c.input = append(c.input, option, value)
		case "-filter_complex":
			c.filters = simplifyFilters(value)
		default:
			if number, err := strconv.ParseFloat(value, 64); err == nil {
				value = strconv.FormatFloat(number, 'f', -1, 64) // "2000000.0" and "2000000" are the same
			}
			c.options[option] = append(c.options[option], value)
		}
	}

	// The Python version names each filter's result s0, s1, and so on. The Go version only names the last ones.
	for i, value := range c.options["-map"] {
		if strings.HasPrefix(value, "[s") {
			if slices.Contains(c.filters, "video "+value) {
				c.options["-map"][i] = "[v]"
			} else {
				c.options["-map"][i] = "[a]"
			}
		}
	}
	for i, filter := range c.filters {
		if strings.HasPrefix(filter, "video [") || strings.HasPrefix(filter, "audio [") {
			c.filters[i] = "" // only needed for the step above
		}
	}
	c.filters = slices.DeleteFunc(c.filters, func(filter string) bool { return filter == "" })

	// The Python version sets audio options even when the output has no audio, where they do nothing.
	hasAudio := slices.ContainsFunc(c.options["-map"], func(m string) bool { return m == "[a]" || strings.HasPrefix(m, "0:a") })
	if !hasAudio {
		delete(c.options, "-c:a")
		delete(c.options, "-b:a")
		delete(c.options, "-ac")
	}
	return c
}

var (
	// Two filters in a row, e.g. "[s0];[s0]" between "crop=..." and "scale=..."
	chained     = regexp.MustCompile(`\[s\d+\];\[s\d+\]`)
	resultLabel = regexp.MustCompile(`\[\w+\]$`)
)

// simplifyFilters splits a filter graph into its chains, e.g. "[0:v]crop=1:2:3:4,scale=5:6", without the names of
// their results. It adds an entry like "video [s1]" for each result, so parseCommand can tell what -map refers to.
func simplifyFilters(graph string) []string {
	graph = chained.ReplaceAllStringFunc(graph, func(match string) string {
		from, to, _ := strings.Cut(match, ";")
		if from == to {
			return ","
		}
		return match
	})
	var filters []string
	for _, chain := range strings.Split(graph, ";") {
		kind := "video"
		if strings.HasPrefix(chain, "[0:a") {
			kind = "audio"
		}
		filters = append(filters, resultLabel.ReplaceAllString(chain, ""), kind+" "+resultLabel.FindString(chain))
	}
	return filters
}

func TestCommandForDisplay(t *testing.T) {
	args := []string{"-i", "my clip.mp4", "-map", "[v]", "-b:v", "4000000"}
	tests := []struct {
		goos string
		args []string
		want string
	}{
		{"linux", args, `ffmpeg -i 'my clip.mp4' -map '[v]' -b:v 4000000`},
		{"windows", args, `ffmpeg -i "my clip.mp4" -map "[v]" -b:v 4000000`},
		{"linux", []string{"it's.mp4"}, `ffmpeg 'it'"'"'s.mp4'`},
		{"windows", []string{`C:\clips\100%.mp4`, `C:\clips\a.mp4`}, `ffmpeg "C:\clips\100%.mp4" C:\clips\a.mp4`},
		{"linux", []string{""}, `ffmpeg ''`},
	}
	for _, test := range tests {
		if got := commandForDisplay(test.args, test.goos); got != test.want {
			t.Errorf("%s: got %s, want %s", test.goos, got, test.want)
		}
	}
}

// gameClip is the baseline's "game clip" video: 2 minutes of 1080p60 with one audio track.
func gameClip(t *testing.T) *Video {
	t.Helper()
	videos, _ := loadBaseline(t)
	video, err := parseProbe("My Clip.mp4", videos["game clip"])
	if err != nil {
		t.Fatal(err)
	}
	video.FFmpeg.Version = "9.0.1"
	return video
}

func TestOutputFolderGetsAGeneratedName(t *testing.T) {
	folder := t.TempDir()
	p, err := newPlan(gameClip(t), Settings{TargetMiB: 10, Codec: "vp9", Output: folder})
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(p.output) != folder {
		t.Errorf("saved to %s, want it in %s", p.output, folder)
	}
	if name := filepath.Base(p.output); !regexp.MustCompile(`^small_My_Clip_vp9_\d{14}\.webm$`).MatchString(name) {
		t.Errorf("unexpected file name %s", name)
	}
}

func TestStatsFolder(t *testing.T) {
	for codecName, want := range map[string]string{
		"x264": "-pass 2 -passlogfile " + filepath.Join("stats", "ffmpeg2pass"),
		"x265": "-x265-params pass=2:stats=stats/x265_2pass.log",
	} {
		p, err := newPlan(gameClip(t), Settings{TargetMiB: 10, Codec: codecName, Output: "small.mp4"})
		if err != nil {
			t.Fatal(err)
		}
		passes, err := p.passes(10, "stats")
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(passes[1].args, " "); !strings.Contains(got, want) {
			t.Errorf("%s: %q isn't in %s", codecName, want, got)
		}
	}
	if runtime.GOOS == "windows" {
		p := &plan{codec: codecs[slices.IndexFunc(codecs, func(c codec) bool { return c.name == "x265" })]}
		want := `pass=1:stats=C\:/Temp/ff4d/x265_2pass.log`
		if got := p.statsArgs(1, `C:\Temp\ff4d`)[1]; got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}

func TestWarnings(t *testing.T) {
	hdr := gameClip(t)
	hdr.HDR = true
	hdr.FFmpeg.Version = "7.1"
	tests := []struct {
		name     string
		video    *Video
		settings Settings
		want     string // part of the warning, or "" for none
	}{
		{"nothing wrong", gameClip(t), Settings{Resolution: "1280x720", FrameRate: 60}, ""},
		{"higher frame rate", gameClip(t), Settings{FrameRate: 120}, "higher than the video's (60)"},
		{"stretched", gameClip(t), Settings{Resolution: "1000x1000"}, "look stretched"},
		{"HDR", hdr, Settings{}, "washed out"},
		{"file name without a time", gameClip(t), Settings{FilenameTimes: true}, "whole video"},
		{"wrong extension", gameClip(t), Settings{Output: "small.mkv"}, "saving to small.mp4"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			test.settings.TargetMiB = 10
			test.settings.Codec = "x264"
			if test.settings.Output == "" {
				test.settings.Output = "small.mp4"
			}
			p, err := newPlan(test.video, test.settings)
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Join(p.warnings, "\n")
			if test.want == "" && got != "" || !strings.Contains(got, test.want) {
				t.Errorf("got warnings %q, want %q", got, test.want)
			}
		})
	}
}
