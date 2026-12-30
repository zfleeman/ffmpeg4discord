package main

import (
	"errors"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// writeConfig saves a config file in a temporary folder and returns its path.
func writeConfig(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestFlagDefaults(t *testing.T) {
	got, err := parseFlags([]string{"clip.mp4"}, "")
	if err != nil {
		t.Fatal(err)
	}
	want := options{settings: settings{targetMiB: 20, audioKbps: 96, codec: "x264"}, video: "clip.mp4"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestEveryFlag(t *testing.T) {
	want := options{
		settings: settings{
			targetMiB: 9.5, output: "out", from: "1", to: "50%", filenameTimes: true, audioKbps: 64, codec: "vp9",
			crop: "0x0x100x100", resolution: "720", frameRate: 30, noAudio: true, mix: true, mixNormalize: true,
			tracks: []int{2, 0}, mono: true, verbose: true,
		},
		video: "my clip.mp4", approx: true, dryRun: true, web: true, port: 5333,
	}
	for name, flags := range map[string]string{
		"short": "-s 9.5 -o out --from 1 --to 50% --filename-times -a 64 -c vp9 -x 0x0x100x100 -r 720 -f 30 -an " +
			"--amix-normalize --astreams 2,0,2 --mono -v --approx --dry-run --web -p 5333",
		"long": "--target-filesize=9.5 --output=out --from=1 --to=50% --filename-times --audio-br=64 --codec=vp9 " +
			"--crop=0x0x100x100 --resolution=720 --framerate=30 --no-audio --amix --amix-normalize --astreams=2,0 " +
			"--mono --verbose --approx --dry-run --web --port=5333",
	} {
		t.Run(name, func(t *testing.T) {
			got, err := parseFlags(append(strings.Fields(flags), "my clip.mp4"), "")
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("\n got %+v\nwant %+v", got, want)
			}
		})
	}
}

func TestBadCommandLines(t *testing.T) {
	otherSystemsCodec := "h264_videotoolbox"
	if runtime.GOOS == "darwin" {
		otherSystemsCodec = "h264_amf"
	}
	for args, want := range map[string]string{
		"":                                      "which video?",
		"-s 10":                                 "which video?",
		"clip.mp4 -s 10 -an":                    "ff4d -s 10 -an clip.mp4",
		"-c vp9 clip.mp4 -s 10":                 "ff4d -c vp9 -s 10 clip.mp4",
		"my clip.mp4":                           "put quotes around it",
		"-s 10MB clip.mp4":                      "for flag -s: use a number, e.g. 10",
		"-a loud clip.mp4":                      "for flag -a: use a number, e.g. 96",
		"-f 29.97 clip.mp4":                     "for flag -f: use a whole number, e.g. 30",
		"--no-amix clip.mp4":                    "use --amix=false",
		"--no-codec clip.mp4":                   "not defined: -no-codec",
		"--sise 10 clip.mp4":                    "-sise",
		"--astreams 0,-1 clip.mp4":              "starting at 0",
		"-c mpeg2 clip.mp4":                     "isn't available on this computer",
		"--config a.json --no-config clip.mp4":  "can't be used together",
		"-c " + otherSystemsCodec + " clip.mp4": "isn't available on this computer",
	} {
		_, err := parseFlags(strings.Fields(args), "")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("ff4d %s: got error %v, want it to include %q", args, err, want)
		}
	}
}

func TestHelpCoversEveryFlag(t *testing.T) {
	if _, err := parseFlags([]string{"-h"}, ""); !errors.Is(err, flag.ErrHelp) {
		t.Errorf("-h: got %v, want flag.ErrHelp", err)
	}
	var help strings.Builder
	printHelp(&help)
	if strings.Contains(help.String(), "%!") {
		t.Error("the help text has a broken % in it")
	}
	for short, long := range shortNames {
		if !strings.Contains(help.String(), "-"+short+", --"+long) {
			t.Errorf("-%s, --%s isn't in the help", short, long)
		}
	}
	for _, long := range []string{"approx", "from", "to", "filename-times", "amix", "amix-normalize", "astreams",
		"mono", "dry-run", "web", "config", "no-config", "version", "help"} {
		if !strings.Contains(help.String(), "--"+long+" ") {
			t.Errorf("--%s isn't in the help", long)
		}
	}
}

func TestConfigFile(t *testing.T) {
	path := writeConfig(t, `{
		"target_filesize": 10, "codec": "vp9", "resolution": 720, "to": "95%", "astreams": [0, 2], "amix": true,
		"audio_br": 64.5, "framerate": null, "output": "my clips"
	}`)
	want := options{
		settings: settings{targetMiB: 10, codec: "vp9", resolution: "720", to: "95%", tracks: []int{0, 2}, mix: true,
			audioKbps: 64.5, output: "my clips"},
		video: "clip.mp4", config: path,
	}

	for name, args := range map[string][]string{
		"named with --config": {"--config", path, "clip.mp4"},
		"in the usual place":  {"clip.mp4"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := parseFlags(args, path)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("\n got %+v\nwant %+v", got, want)
			}
		})
	}

	t.Run("flags win", func(t *testing.T) {
		// 20 is the default, so this also checks that typing a default value counts
		got, err := parseFlags(strings.Fields("-s 20 --codec x264 --amix=false --astreams 1 clip.mp4"), path)
		if err != nil {
			t.Fatal(err)
		}
		if got.targetMiB != 20 || got.codec != "x264" || got.mix || !reflect.DeepEqual(got.tracks, []int{1}) {
			t.Errorf("the config file replaced a typed flag: %+v", got)
		}
		if got.resolution != "720" {
			t.Errorf("got resolution %q, want the config file's 720", got.resolution)
		}
	})

	t.Run("--no-config", func(t *testing.T) {
		got, err := parseFlags([]string{"--no-config", "clip.mp4"}, path)
		if err != nil {
			t.Fatal(err)
		}
		if got.config != "" || got.targetMiB != 20 {
			t.Errorf("the config file was used: %+v", got)
		}
	})
}

func TestBadConfigFiles(t *testing.T) {
	for text, want := range map[string]string{
		`{"framrate": 30}`:            `did you mean "framerate"?`,
		`{"target_size": 30}`:         `did you mean "target_filesize"?`,
		`{"zzz": 1}`:                  `unknown setting "zzz"`,
		`{"s": 10}`:                   `unknown setting "s"`,
		`{"config": "other.json"}`:    `unknown setting "config"`,
		`{"target_filesize": "ten"}`:  `target_filesize can't be "ten": use a number`,
		`{"amix": "yes"}`:             `amix can't be "yes"`,
		`{"codec": "mpeg2"}`:          `"mpeg2" isn't available`,
		`{"target_filesize": 10,}`:    "isn't valid JSON",
		`{"output": 123}`:             `output can't be "123": put the file or folder name in quotes`,
		`{"output": ["a", "b"]}`:      "not a list",
		`{"output": {"folder": "a"}}`: "not a group",
		`{"astreams": [[0]]}`:         "starting at 0",
		// Both problems, in the same order every time
		`{"zzz": 1, "amix": "yes"}`: "amix can't be \"yes\": parse error\n",
	} {
		_, err := parseFlags([]string{"--config", writeConfig(t, text), "clip.mp4"}, "")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got error %v, want it to include %q", text, err, want)
		}
	}
	for text, want := range map[string][]int{
		`{"astreams": [2, 0]}`: {2, 0}, `{"astreams": ["1 ", " 0"]}`: {1, 0}, `{"astreams": 1}`: {1}, `{"astreams": []}`: nil,
	} {
		o, err := parseFlags([]string{"--config", writeConfig(t, text), "clip.mp4"}, "")
		if err != nil || !reflect.DeepEqual(o.tracks, want) {
			t.Errorf("%s: got tracks %v and error %v, want %v", text, o.tracks, err, want)
		}
	}
	if _, err := parseFlags([]string{"--config", "missing.json", "clip.mp4"}, ""); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing config file: got %v", err)
	}
}

func TestMacsDoNotOfferNVENC(t *testing.T) {
	offered := slices.Contains(availableCodecs(), "h264_nvenc")
	if offered != (runtime.GOOS != "darwin") {
		t.Errorf("h264_nvenc offered on %s: %v", runtime.GOOS, offered)
	}
}
