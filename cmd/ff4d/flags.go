package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// options is everything the user can choose on the command line.
type options struct {
	settings
	video   string // the file to compress
	approx  bool   // keep the first encode, even if it's over the target
	dryRun  bool
	web     bool
	port    int // 0 picks a free one
	version bool
	config  string // the config file that was used, or ""
}

const helpText = `ff4d compresses a video to fit under a file size.

Usage:
  ff4d [flags] video

Examples:
  ff4d -s 10 clip.mp4                          Fit the whole video into 10 MiB
  ff4d -s 10 --from 0:10 --to 0:30 clip.mp4    Keep 20 seconds of it
  ff4d -s 10 -c x265 -r 720 clip.mp4           Use HEVC and scale it down to 720p
  ff4d --web clip.mp4                          Choose the settings in your browser

Size and quality:
  -s, --target-filesize MIB   Stay under this size (default 20)
      --approx                Keep the first encode, even if it's a little over
  -c, --codec NAME            Video codec (default x264). See the list below.
  -a, --audio-br KBPS         Audio bitrate (default 96)

Trim:
      --from TIME             Start here: a timestamp, seconds, or a percentage, e.g. 1:30, 90, or 75%%
      --to TIME               Stop here, in the same formats
      --filename-times        Read the times from the file name, e.g. 000010-000030.mp4

Picture:
  -r, --resolution SIZE       Scale to a width and height, a height, or a percentage, e.g. 1280x720, 720, or 50%%
  -x, --crop AREA             Keep this area: x offset, y offset, width, and height, e.g. 440x0x2560x1440
  -f, --framerate FPS         Lower the frame rate

Audio:
  -an, --no-audio             Leave the audio out
      --amix                  Mix the audio tracks into one. Without this, only the first track is kept.
      --amix-normalize        Mix the audio tracks and even out their volume
      --astreams LIST         Use only these audio tracks, counting from 0, e.g. 0,2
      --mono                  Mix the audio down to one channel

Output:
  -o, --output PATH           A folder or a file name (default: the current folder)
      --dry-run               Print the ffmpeg commands without running them
  -v, --verbose               Show ffmpeg's detailed logging

Web page:
      --web                   Choose the settings in your browser
  -p, --port NUMBER           Port for the web page (default: any free port)

Other:
      --config FILE           Read settings from this JSON file. Flags you type win over it.
      --no-config             Ignore the default config file:
                              %s
      --version               Print the version
  -h, --help                  Print this help

Codecs on this computer, from most to least compatible:
  %s

More help: https://github.com/zfleeman/ffmpeg4discord
`

// shortNames are the one-dash versions of the flags people type most.
var shortNames = map[string]string{
	"s": "target-filesize", "c": "codec", "a": "audio-br", "r": "resolution", "x": "crop", "f": "framerate",
	"an": "no-audio", "o": "output", "v": "verbose", "p": "port",
}

const defaultTargetMiB = 20

// defaultConfigPath is where ff4d looks for a config file when --config isn't used.
func defaultConfigPath() string {
	folder, err := os.UserConfigDir()
	if err != nil {
		return "" // no home folder, so there's no config file either
	}
	return filepath.Join(folder, "ff4d", "config.json")
}

func printHelp(w io.Writer) {
	fmt.Fprintf(w, helpText, defaultConfigPath(), strings.Join(availableCodecs(), ", "))
}

// parseFlags reads the command line, then fills in anything that wasn't typed from the config file. It returns
// flag.ErrHelp for -h.
func parseFlags(args []string, defaultConfig string) (options, error) {
	var o options
	var noConfig bool
	fs := flag.NewFlagSet("ff4d", flag.ContinueOnError)
	fs.SetOutput(io.Discard) // main prints errors and help
	fs.Usage = func() {}

	o.targetMiB, o.audioKbps = defaultTargetMiB, fallbackAudioKbps
	fs.Func("target-filesize", "", setNumber(&o.targetMiB, "10"))
	fs.BoolVar(&o.approx, "approx", false, "")
	fs.StringVar(&o.codec, "codec", "x264", "")
	fs.Func("audio-br", "", setNumber(&o.audioKbps, "96"))
	fs.StringVar(&o.from, "from", "", "")
	fs.StringVar(&o.to, "to", "", "")
	fs.BoolVar(&o.filenameTimes, "filename-times", false, "")
	fs.StringVar(&o.resolution, "resolution", "", "")
	fs.StringVar(&o.crop, "crop", "", "")
	fs.Func("framerate", "", setWholeNumber(&o.frameRate, "30"))
	fs.BoolVar(&o.noAudio, "no-audio", false, "")
	fs.BoolVar(&o.mix, "amix", false, "")
	fs.BoolVar(&o.mixNormalize, "amix-normalize", false, "")
	fs.Func("astreams", "", func(text string) (err error) {
		o.tracks, err = parseTracks(text)
		return err
	})
	fs.BoolVar(&o.mono, "mono", false, "")
	fs.StringVar(&o.output, "output", "", "")
	fs.BoolVar(&o.dryRun, "dry-run", false, "")
	fs.BoolVar(&o.verbose, "verbose", false, "")
	fs.BoolVar(&o.web, "web", false, "")
	fs.Func("port", "", setWholeNumber(&o.port, "5333"))
	fs.StringVar(&o.config, "config", "", "")
	fs.BoolVar(&noConfig, "no-config", false, "")
	fs.BoolVar(&o.version, "version", false, "")
	for short, long := range shortNames {
		fs.Var(fs.Lookup(long).Value, short, "") // both names share one value
	}

	if err := fs.Parse(args); err != nil {
		return options{}, explainNoFlag(fs, err)
	}
	if o.version {
		return o, nil
	}
	if err := checkFileArgs(fs.Args(), args); err != nil {
		return options{}, err
	}
	o.video = fs.Arg(0)

	if o.config != "" && noConfig {
		return options{}, errors.New("--config and --no-config can't be used together")
	}
	if o.config == "" && !noConfig {
		if _, err := os.Stat(defaultConfig); err == nil {
			o.config = defaultConfig
		}
	}
	if o.config != "" {
		if err := applyConfig(fs, o.config); err != nil {
			return options{}, err
		}
	}

	if !slices.Contains(availableCodecs(), o.codec) {
		return options{}, fmt.Errorf("codec (-c) %q isn't available on this computer: use one of %s",
			o.codec, strings.Join(availableCodecs(), ", "))
	}
	if o.mixNormalize {
		o.mix = true
	}
	return o, nil
}

// setNumber returns a function that reads a flag's number into target. Go's own number flags only say "parse error".
func setNumber(target *float64, example string) func(string) error {
	return func(text string) error {
		number, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return fmt.Errorf("use a number, e.g. %s", example)
		}
		*target = number
		return nil
	}
}

// setWholeNumber is setNumber for flags that can't have a decimal point.
func setWholeNumber(target *int, example string) func(string) error {
	return func(text string) error {
		number, err := strconv.Atoi(text)
		if err != nil {
			return fmt.Errorf("use a whole number, e.g. %s", example)
		}
		*target = number
		return nil
	}
}

// explainNoFlag replaces the error for a flag like --no-amix, which the Python version had, with what to type now.
func explainNoFlag(fs *flag.FlagSet, err error) error {
	name, found := strings.CutPrefix(err.Error(), "flag provided but not defined: -no-")
	if !found || fs.Lookup(name) == nil {
		return err
	}
	if yesNo, ok := fs.Lookup(name).Value.(interface{ IsBoolFlag() bool }); !ok || !yesNo.IsBoolFlag() {
		return err
	}
	return fmt.Errorf("--no-%s isn't a flag: use --%s=false", name, name)
}

// checkFileArgs makes sure what's left after the flags is exactly one file. Go stops reading flags at the first
// argument that isn't one, so a flag typed after the file would otherwise do nothing.
func checkFileArgs(rest, all []string) error {
	switch {
	case len(rest) == 0:
		return errors.New("which video? Add its file name at the end, e.g. ff4d -s 10 clip.mp4")
	case len(rest) == 1:
		return nil
	case strings.HasPrefix(rest[1], "-"):
		flags := slices.Concat(all[:len(all)-len(rest)], rest[1:])
		return fmt.Errorf("flags go before the video. Try:\n  ff4d %s", joinForDisplay(append(flags, rest[0])))
	default:
		return fmt.Errorf("ff4d takes one video, but got %d: %s\nIf the file name has spaces, put quotes around it",
			len(rest), strings.Join(rest, ", "))
	}
}

// parseTracks reads a list of audio tracks, e.g. "0,2". It drops repeats and keeps the order.
func parseTracks(text string) ([]int, error) {
	var tracks []int
	if strings.TrimSpace(text) == "" {
		return nil, nil // every track
	}
	for _, part := range strings.Split(text, ",") {
		track, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil || track < 0 {
			return nil, errors.New("use audio track numbers starting at 0, separated by commas, e.g. 0,2")
		}
		if !slices.Contains(tracks, track) {
			tracks = append(tracks, track)
		}
	}
	return tracks, nil
}

// notInConfig are the flags that only make sense on the command line.
var notInConfig = []string{"config", "no-config", "version"}

// applyConfig sets every flag in a JSON config file, except the ones the user typed. The settings have the same names
// as the long flags, with underscores: {"target_filesize": 10, "codec": "vp9"}.
func applyConfig(fs *flag.FlagSet, path string) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("couldn't open the config file: %w", err)
	}
	defer file.Close()

	var config map[string]any
	decoder := json.NewDecoder(file)
	decoder.UseNumber() // keeps numbers as they were typed, so 10 doesn't turn into 10.0
	if err := decoder.Decode(&config); err != nil {
		return fmt.Errorf("%s isn't valid JSON: %w", path, err)
	}

	typed := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { // Visit only covers flags that were set
		typed[f.Name] = true
		typed[shortNames[f.Name]] = true
	})

	var problems []error
	for _, key := range slices.Sorted(maps.Keys(config)) { // sorted, because Go loops over a map in a random order
		value, name := config[key], strings.ReplaceAll(key, "_", "-")
		if fs.Lookup(name) == nil || shortNames[name] != "" || slices.Contains(notInConfig, name) {
			problems = append(problems, fmt.Errorf("%s has an unknown setting %q%s", path, key, suggestSetting(fs, key)))
			continue
		}
		if value == nil || typed[name] { // null means "use the default"
			continue
		}
		text, err := configText(name, value)
		if err == nil {
			err = fs.Set(name, text)
		}
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %s can't be %q: %w", path, key, text, err))
		}
	}
	return errors.Join(problems...)
}

// configText turns a setting's JSON value into what the user would type after its flag. The flag checks it from there.
func configText(name string, value any) (string, error) {
	text := fmt.Sprint(value)
	switch value := value.(type) {
	case string:
		return value, nil
	case []any:
		if name == "astreams" { // [0, 2] is "0,2"
			tracks := make([]string, len(value))
			for i, track := range value {
				tracks[i] = fmt.Sprint(track)
			}
			return strings.Join(tracks, ","), nil
		}
		return text, errors.New("this setting takes one value, not a list")
	case map[string]any:
		return text, errors.New("this setting takes one value, not a group in { }")
	}
	if name == "output" { // the only setting where any text is fine, so nothing after this would notice
		return text, errors.New("put the file or folder name in quotes")
	}
	return text, nil
}

// suggestSetting returns ", did you mean ...?" when a config setting looks like a misspelled one.
func suggestSetting(fs *flag.FlagSet, key string) string {
	best, bestDistance := "", len(key)/3+1 // allow about one typo for every three letters
	fs.VisitAll(func(f *flag.Flag) {
		name := strings.ReplaceAll(f.Name, "-", "_")
		if shortNames[f.Name] != "" || slices.Contains(notInConfig, f.Name) {
			return
		}
		if distance := editDistance(key, name); distance <= bestDistance {
			best, bestDistance = name, distance-1 // the next one has to be closer
		}
	})
	if best == "" {
		return ""
	}
	return fmt.Sprintf(", did you mean %q?", best)
}

// editDistance counts the letters to add, remove, or replace to turn a into b (the Levenshtein distance).
func editDistance(a, b string) int {
	// row[j] is the distance between the part of a we've read and the first j letters of b
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := range len(a) {
		diagonal := row[0]
		row[0] = i + 1
		for j := range len(b) {
			replace := diagonal
			if a[i] != b[j] {
				replace++
			}
			diagonal = row[j+1]
			row[j+1] = min(replace, row[j]+1, row[j+1]+1)
		}
	}
	return row[len(b)]
}
