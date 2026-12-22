package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/zfleeman/ffmpeg4discord/internal/twopass"
)

// DefaultTargetFilesize is the default target output size in MiB.
const DefaultTargetFilesize = 20.0

// Args holds the fully parsed and merged CLI + config arguments for one ff4d run.
type Args struct {
	Filename        string
	Output          string
	FilenameTimes   bool
	Approx          bool
	DryRun          bool
	Start           string
	End             string
	TargetFilesize  float64
	AudioBitrate    float64
	Codec           string
	Verbose         bool
	Crop            string
	Resolution      string
	Framerate       int
	NoAudio         bool
	Amix            bool
	AmixNormalize   bool
	AudioStreams    []int
	AudioStreamsSet bool // distinguishes "omitted/all" (false) from explicit empty [] (true)
	Web             bool
	Port            int
}

// ParseOptions allows tests to control OS, config directory, port probing, and output streams.
type ParseOptions struct {
	GOOS          string
	UserConfigDir func() (string, error)
	IsPortInUse   func(port int) bool
	RandPort      func() int
	Stderr        io.Writer
	Logger        *log.Logger
}

// Parse reads flags from argv (without the program name), merges any JSON config file,
// validates all settings, and returns the resulting Args.
func Parse(argv []string) (Args, error) {
	return ParseWithOptions(argv, ParseOptions{})
}

// ParseWithOptions is Parse with injectable OS/IO hooks for unit testing.
func ParseWithOptions(argv []string, opts ParseOptions) (Args, error) {
	if opts.GOOS == "" {
		opts.GOOS = runtime.GOOS
	}
	if opts.UserConfigDir == nil {
		opts.UserConfigDir = os.UserConfigDir
	}
	if opts.IsPortInUse == nil {
		opts.IsPortInUse = IsPortInUse
	}
	if opts.RandPort == nil {
		opts.RandPort = func() int { return 5000 + rand.IntN(1001) }
	}
	if opts.Stderr == nil {
		opts.Stderr = os.Stderr
	}
	if opts.Logger == nil {
		opts.Logger = log.Default()
	}

	availableCodecs := twopass.AvailableCodecsForOS(opts.GOOS)

	var (
		args        Args
		astreamsRaw string
		configPath  string
		noConfig    bool
	)

	fs := flag.NewFlagSet("ff4d", flag.ContinueOnError)
	fs.SetOutput(opts.Stderr)
	fs.Usage = func() {
		printUsage(opts.Stderr, availableCodecs)
	}

	// Register each option with both its short and long name pointing to the same variable.
	fs.StringVar(&args.Output, "o", "", "")
	fs.StringVar(&args.Output, "output", "", "")

	fs.BoolVar(&args.FilenameTimes, "filename-times", false, "")
	fs.BoolVar(&args.Approx, "approx", false, "")
	fs.BoolVar(&args.DryRun, "dry-run", false, "")

	fs.StringVar(&args.Start, "from", "", "")
	fs.StringVar(&args.End, "to", "", "")

	fs.Float64Var(&args.TargetFilesize, "s", DefaultTargetFilesize, "")
	fs.Float64Var(&args.TargetFilesize, "target-filesize", DefaultTargetFilesize, "")

	fs.Float64Var(&args.AudioBitrate, "a", twopass.FallbackAudioBitrateKbps, "")
	fs.Float64Var(&args.AudioBitrate, "audio-br", twopass.FallbackAudioBitrateKbps, "")

	fs.StringVar(&args.Codec, "c", "x264", "")
	fs.StringVar(&args.Codec, "codec", "x264", "")

	fs.BoolVar(&args.Verbose, "v", false, "")
	fs.BoolVar(&args.Verbose, "verbose", false, "")

	fs.StringVar(&args.Crop, "x", "", "")
	fs.StringVar(&args.Crop, "crop", "", "")

	fs.StringVar(&args.Resolution, "r", "", "")
	fs.StringVar(&args.Resolution, "resolution", "", "")

	fs.IntVar(&args.Framerate, "f", 0, "")
	fs.IntVar(&args.Framerate, "framerate", 0, "")

	fs.BoolVar(&args.NoAudio, "an", false, "")
	fs.BoolVar(&args.NoAudio, "no-audio", false, "")

	fs.BoolVar(&args.Amix, "amix", false, "")
	fs.BoolVar(&args.AmixNormalize, "amix-normalize", false, "")
	fs.StringVar(&astreamsRaw, "astreams", "", "")

	fs.StringVar(&configPath, "config", "", "")
	fs.BoolVar(&noConfig, "no-config", false, "")

	fs.BoolVar(&args.Web, "web", false, "")
	fs.IntVar(&args.Port, "p", 0, "")
	fs.IntVar(&args.Port, "port", 0, "")

	if err := fs.Parse(argv); err != nil {
		return Args{}, err
	}

	// Track which canonical settings were explicitly passed on the command line so they
	// always win over values in a JSON config file, even when matching the built-in default.
	explicit := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) {
		if key, ok := flagToConfigKey[f.Name]; ok {
			explicit[key] = true
		}
	})

	if explicit["config"] && noConfig {
		return Args{}, errors.New("--config and --no-config cannot be used together")
	}

	positional := fs.Args()
	if len(positional) == 0 {
		return Args{}, errors.New("missing input filename (usage: ff4d [flags] <filename>)")
	}
	if len(positional) > 1 {
		for _, extra := range positional[1:] {
			if strings.HasPrefix(extra, "-") {
				return Args{}, fmt.Errorf(
					"unexpected argument %q after filename %q: flags must come before the filename, e.g. ff4d -s 10 %s",
					extra, positional[0], positional[0],
				)
			}
		}
		return Args{}, fmt.Errorf("expected 1 input filename, got %d", len(positional))
	}
	args.Filename = positional[0]

	// Resolve default config file when neither --config nor --no-config was given.
	if configPath == "" && !noConfig {
		if found, ok := findDefaultConfig(opts.UserConfigDir, opts.Logger); ok {
			configPath = found
		}
	}

	var configAstreams any
	var configAstreamsSet bool
	if configPath != "" {
		merged, err := loadConfigChain(configPath, availableCodecs)
		if err != nil {
			return Args{}, err
		}
		if err := applyConfig(&args, merged, explicit, &configAstreams, &configAstreamsSet); err != nil {
			return Args{}, err
		}
	}

	if !slices.Contains(availableCodecs, args.Codec) {
		return Args{}, fmt.Errorf(
			"invalid codec %q (choose from: %s)",
			args.Codec, strings.Join(availableCodecs, ", "),
		)
	}

	// Parse --astreams from the CLI if set, otherwise from the JSON config.
	if explicit["astreams"] {
		streams, set, err := parseAstreams(astreamsRaw)
		if err != nil {
			return Args{}, err
		}
		args.AudioStreams = streams
		args.AudioStreamsSet = set
	} else if configAstreamsSet {
		streams, set, err := parseAstreams(configAstreams)
		if err != nil {
			return Args{}, err
		}
		args.AudioStreams = streams
		args.AudioStreamsSet = set
	}

	// Normalizing only applies to mixed audio, so --amix-normalize turns on --amix.
	if args.AmixNormalize {
		args.Amix = true
	}

	if args.Web {
		args.Port = assignPort(args.Port, opts.IsPortInUse, opts.RandPort, opts.Logger)
	} else {
		args.Port = 0
	}

	return args, nil
}

// IsPortInUse reports whether 127.0.0.1:port cannot be bound because something is already listening on it.
func IsPortInUse(port int) bool {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return true
	}
	_ = ln.Close()
	return false
}

func assignPort(requested int, inUse func(int) bool, pick func() int, logger *log.Logger) int {
	port := requested
	if port == 0 {
		port = pick()
	}
	for inUse(port) {
		logger.Printf("Port %d is already in use. Retrying with a new port.", port)
		port = pick()
	}
	return port
}

// parseAstreams converts a comma-separated string ("0,2") or JSON slice ([0, 2]) into
// unique 0-based stream indices while preserving order.
func parseAstreams(raw any) ([]int, bool, error) {
	if raw == nil {
		return nil, false, nil
	}

	var parts []string
	switch v := raw.(type) {
	case string:
		if v == "" {
			return nil, false, nil
		}
		parts = strings.Split(v, ",")
	case []any:
		if len(v) == 0 {
			return []int{}, true, nil
		}
		parts = make([]string, 0, len(v))
		for _, item := range v {
			switch n := item.(type) {
			case float64:
				if n != float64(int(n)) {
					return nil, false, invalidAstreamsErr(raw)
				}
				parts = append(parts, strconv.Itoa(int(n)))
			case int:
				parts = append(parts, strconv.Itoa(n))
			case string:
				parts = append(parts, n)
			default:
				return nil, false, invalidAstreamsErr(raw)
			}
		}
	default:
		return nil, false, invalidAstreamsErr(raw)
	}

	seen := make(map[int]bool, len(parts))
	out := make([]int, 0, len(parts))
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if !isASCIIDigits(trimmed) {
			return nil, false, invalidAstreamsErr(raw)
		}
		idx, err := strconv.Atoi(trimmed)
		if err != nil {
			return nil, false, invalidAstreamsErr(raw)
		}
		if !seen[idx] {
			seen[idx] = true
			out = append(out, idx)
		}
	}
	return out, true, nil
}

func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func invalidAstreamsErr(raw any) error {
	return fmt.Errorf(
		"invalid --astreams value %v. Use audio track numbers starting at 0, separated by commas, e.g. 0,2",
		raw,
	)
}

func printUsage(w io.Writer, codecs []string) {
	fmt.Fprintf(w, `Usage: ff4d [flags] <filename>

Compresses a video file to a target file size with FFmpeg two-pass encoding.
Flags must come before the input filename (e.g. ff4d -s 10 -c x265 clip.mp4).
Boolean flags can be turned off with --flag=false (e.g. --approx=false).

Options:
  -o, --output <path>           Output directory or file path (default: current directory)
  -s, --target-filesize <MiB>   Target output file size in MiB (default: %g)
  -a, --audio-br <kbps>         Audio bitrate in kbps (default: %d)
  -c, --codec <name>            Video codec: %s (default: x264)
  -r, --resolution <spec>       Output resolution: WIDTHxHEIGHT, height, or percent (e.g. 1280x720, 720, 50%%)
  -x, --crop <spec>             Crop dimensions: XxYxWxH (e.g. 255x0x1410x1080)
  -f, --framerate <fps>         Desired output frame rate (FPS)
      --from <time>             Start time as HH:MM:SS, seconds, or percent (e.g. 00:00:10.5, 90, 75%%)
      --to <time>               End time in the same formats as --from
      --filename-times          Read start/end times from the input filename
      --approx                  Encode once without retrying if over the target size
      --dry-run                 Print FFmpeg commands without encoding (ignored with --web)
  -an, --no-audio               Exclude audio from the output
      --amix                    Mix selected audio streams into one track
      --amix-normalize          Normalize volume when mixing audio (implies --amix)
      --astreams <list>         Comma-separated 0-based audio stream indexes (e.g. 0,1)
  -v, --verbose                 Show detailed FFmpeg logs
      --config <file>           JSON file containing saved configuration
      --no-config               Do not read the default configuration file
      --web                     Launch the Web UI in your browser
  -p, --port <num>              Local port for the Web UI (default: random free port 5000-6000)

For more help: https://github.com/zfleeman/ffmpeg4discord
`, DefaultTargetFilesize, twopass.FallbackAudioBitrateKbps, strings.Join(codecs, ", "))
}
