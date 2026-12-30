package main

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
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
	v, err := parseProbe(c.File, videos[c.Video])
	if err != nil {
		t.Fatal(err)
	}
	v.ffmpeg = ffmpegBuild{version: c.FFmpeg, configuration: c.Configuration}

	old := baselineSettings{Codec: "x264"}
	if err := json.Unmarshal(c.Settings, &old); err != nil {
		t.Fatal(err)
	}
	return newPlan(v, settings{
		targetMiB: old.TargetFilesize, output: old.Output, from: old.Start, to: old.End, filenameTimes: old.FilenameTimes,
		audioKbps: old.AudioBr, codec: old.Codec, crop: old.Crop, resolution: old.Resolution, frameRate: old.Framerate,
		noAudio: old.NoAudio, mix: old.Amix, mixNormalize: old.AmixNormalize, tracks: old.Astreams,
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
			passes, err := p.passes(p.settings.targetMiB, "")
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

func TestQuoteArgs(t *testing.T) {
	args := []string{"-i", "my clip.mp4", "-map", "[v]", "-b:v", "4000000"}
	tests := []struct {
		goos string
		args []string
		want string
	}{
		{"linux", args, `-i 'my clip.mp4' -map '[v]' -b:v 4000000`},
		{"windows", args, `-i "my clip.mp4" -map "[v]" -b:v 4000000`},
		{"linux", []string{"it's.mp4"}, `'it'"'"'s.mp4'`},
		{"windows", []string{`C:\clips\100%.mp4`, `C:\clips\a.mp4`}, `"C:\clips\100%.mp4" C:\clips\a.mp4`},
		{"linux", []string{""}, `''`},
	}
	for _, test := range tests {
		if got := quoteArgs(test.args, test.goos); got != test.want {
			t.Errorf("%s: got %s, want %s", test.goos, got, test.want)
		}
	}
}

// gameClip is the baseline's "game clip" video: 2 minutes of 1080p60 with one audio track.
func gameClip(t *testing.T) *video {
	t.Helper()
	videos, _ := loadBaseline(t)
	v, err := parseProbe("My Clip.mp4", videos["game clip"])
	if err != nil {
		t.Fatal(err)
	}
	v.ffmpeg.version = "9.0.1"
	return v
}

func TestOutputFolderGetsAGeneratedName(t *testing.T) {
	folder := t.TempDir()
	p, err := newPlan(gameClip(t), settings{targetMiB: 10, codec: "vp9", output: folder})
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

func TestOutputFolderHasToExist(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "clips") + "/"
	_, err := newPlan(gameClip(t), settings{targetMiB: 10, codec: "x264", output: missing})
	if err == nil || !strings.Contains(err.Error(), "doesn't exist") {
		t.Errorf("%s: got error %v, want it to say the folder doesn't exist", missing, err)
	}
}

func TestOddSizedVideo(t *testing.T) {
	for _, test := range []struct {
		codec, resolution, want string
	}{
		{"x264", "", "[0:v]crop=1280:720:0:0[v]"},
		{"x265", "", "[0:v]crop=1280:720:0:0[v]"},
		{"x264", "480", "[0:v]scale=-2:480[v]"},
		{"vp9", "", ""}, // VP9 can encode odd sizes
	} {
		v := gameClip(t)
		v.width, v.height = 1281, 721
		p, err := newPlan(v, settings{targetMiB: 10, codec: test.codec, resolution: test.resolution, output: "small"})
		if err != nil {
			t.Fatal(err)
		}
		if p.videoFilter != test.want {
			t.Errorf("%s at %q: got filter %q, want %q", test.codec, test.resolution, p.videoFilter, test.want)
		}
		// Trimming the picture without saying so would be a surprise
		trimmed := strings.Contains(test.want, "crop")
		if warned := strings.Contains(strings.Join(p.warnings, "\n"), "trimming this 1281x721 video to 1280x720"); warned != trimmed {
			t.Errorf("%s at %q: got warnings %q, want one about trimming: %v", test.codec, test.resolution, p.warnings, trimmed)
		}
	}
}

func TestMono(t *testing.T) {
	const mono = "aresample=rematrix_maxval=1,aformat=channel_layouts=mono[a]"
	videos, _ := loadBaseline(t)
	for _, test := range []struct {
		name     string
		video    string
		settings settings
		want     string // the audio filter
		channels string // the value of -ac, or "" when there's no audio
	}{
		{"off", "game clip", settings{}, "", "2"},
		{"one track", "game clip", settings{mono: true}, "[0:a:0]" + mono, "1"},
		{"keeps the first track", "game clip, 2 audio tracks", settings{mono: true}, "[0:a:0]" + mono, "1"},
		{"picked track", "game clip, 2 audio tracks", settings{mono: true, tracks: []int{1}}, "[0:a:1]" + mono, "1"},
		{"mixed tracks", "game clip, 2 audio tracks", settings{mono: true, mix: true},
			"[0:a:0][0:a:1]amix=inputs=2:normalize=0," + mono, "1"},
		{"no audio", "game clip", settings{mono: true, noAudio: true}, "", ""},
		{"no audio in the video", "game clip, no audio", settings{mono: true}, "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			v, err := parseProbe("clip.mp4", videos[test.video])
			if err != nil {
				t.Fatal(err)
			}
			test.settings.targetMiB, test.settings.codec, test.settings.output = 10, "x264", "small.mp4"
			p, err := newPlan(v, test.settings)
			if err != nil {
				t.Fatal(err)
			}
			if p.audioFilter != test.want {
				t.Errorf("got filter %q, want %q", p.audioFilter, test.want)
			}
			passes, err := p.passes(10, "")
			if err != nil {
				t.Fatal(err)
			}
			if slices.Contains(passes[0].args, "-ac") || strings.Contains(strings.Join(passes[0].args, " "), "[a]") {
				t.Errorf("the first pass shouldn't have any audio: %q", passes[0].args)
			}
			if test.channels == "" {
				if slices.Contains(passes[1].args, "-ac") {
					t.Errorf("-ac is set without any audio: %q", passes[1].args)
				}
			} else if got := valueOf(t, passes[1].args, "-ac"); got != test.channels {
				t.Errorf("got %s channels, want %s", got, test.channels)
			}
		})
	}
}

func TestOpusBitrateLimit(t *testing.T) {
	for _, test := range []struct {
		codec string
		kbps  float64
		mono  bool
		want  string // part of the error, or "" for none
	}{
		{"vp9", 256, true, ""},
		{"vp9", 320, true, "320 kbps is too high for mono audio with vp9: use an audio bitrate (-a) of 256 or less"},
		{"av1", 320, false, ""},
		{"av1", 600, false, "600 kbps is too high for stereo audio with av1: use an audio bitrate (-a) of 512 or less"},
		{"x264", 600, true, ""}, // AAC
	} {
		_, err := newPlan(gameClip(t), settings{targetMiB: 100, audioKbps: test.kbps, codec: test.codec, mono: test.mono,
			output: "small.mp4"})
		if test.want == "" && err != nil || test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
			t.Errorf("%s at %g kbps, mono %v: got error %v, want %q", test.codec, test.kbps, test.mono, err, test.want)
		}
	}
}

func TestNewPlanListsEveryProblem(t *testing.T) {
	good := settings{targetMiB: 10, audioKbps: 96, codec: "x264", output: "small.mp4"}
	for _, test := range []struct {
		name   string
		change func(s *settings)
		want   []string // part of each problem, in order
	}{
		{"size", func(s *settings) { s.targetMiB = math.NaN() }, []string{"target size (-s) must be"}},
		{"no size", func(s *settings) { s.targetMiB = 0 }, []string{"target size (-s) must be"}},
		{"audio bitrate", func(s *settings) { s.audioKbps = math.NaN() }, []string{"audio bitrate (-a) must be"}},
		{"frame rate", func(s *settings) { s.frameRate = -1 }, []string{"frame rate (-f)"}},
		{"crop without a width", func(s *settings) { s.crop = "0x0x0x100" }, []string{"0x0x0x100 is empty"}},
		{"crop without a height", func(s *settings) { s.crop = "0x0x100x0" }, []string{"0x0x100x0 is empty"}},
		{"everything", func(s *settings) {
			*s = settings{targetMiB: -1, audioKbps: -1, frameRate: -1, codec: "mpeg2", from: "soon", to: "later",
				tracks: []int{7}, crop: "0x0", resolution: "720p", output: filepath.Join("missing", "small.mp4")}
		}, []string{"-s", "-a", "-f", "unknown codec", `"soon"`, `"later"`, "audio track 7", "invalid crop", "invalid resolution",
			"doesn't exist"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := good
			test.change(&s)
			_, err := newPlan(gameClip(t), s)
			if err == nil {
				t.Fatal("got no error")
			}
			problems := splitErrors(err)
			if len(problems) != len(test.want) {
				t.Fatalf("got %d problems, want %d:\n%v", len(problems), len(test.want), err)
			}
			for i, want := range test.want {
				if !strings.Contains(problems[i].Error(), want) {
					t.Errorf("got %q, want %q in it", problems[i], want)
				}
			}
		})
	}
}

func TestStatsFolder(t *testing.T) {
	for codecName, want := range map[string]string{
		"x264": "-pass 2 -passlogfile " + filepath.Join("stats", "ffmpeg2pass"),
		"x265": "-x265-params pass=2:stats=stats/x265_2pass.log",
	} {
		p, err := newPlan(gameClip(t), settings{targetMiB: 10, codec: codecName, output: "small.mp4"})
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

	// A Windows path has a colon after the drive letter, and any path can have a quote. ffmpeg needs a \ before both.
	x265, err := findCodec("x265")
	if err != nil {
		t.Fatal(err)
	}
	p := &plan{codec: x265}
	if got, want := p.statsArgs(1, "C:/it's")[1], `pass=1:stats=C\:/it\'s/x265_2pass.log`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestWarnings(t *testing.T) {
	hdr := gameClip(t)
	hdr.hdr = true
	hdr.ffmpeg.version = "7.1"
	tests := []struct {
		name     string
		video    *video
		settings settings
		want     string // part of the warning, or "" for none
	}{
		{"nothing wrong", gameClip(t), settings{resolution: "1280x720", frameRate: 60}, ""},
		{"higher frame rate", gameClip(t), settings{frameRate: 120}, "higher than the video's (60)"},
		{"stretched", gameClip(t), settings{resolution: "1000x1000"}, "look stretched"},
		{"HDR", hdr, settings{}, "washed out"},
		{"file name without a time", gameClip(t), settings{filenameTimes: true}, "whole video"},
		{"wrong extension", gameClip(t), settings{output: "small.mkv"}, "saving to small.mp4"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			test.settings.targetMiB = 10
			test.settings.codec = "x264"
			if test.settings.output == "" {
				test.settings.output = "small.mp4"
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
