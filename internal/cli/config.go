package cli

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// flagToConfigKey maps every CLI flag name (short and long) to its JSON config key.
var flagToConfigKey = map[string]string{
	"o":               "output",
	"output":          "output",
	"filename-times":  "filename_times",
	"approx":          "approx",
	"dry-run":         "dry_run",
	"from":            "from",
	"to":              "to",
	"s":               "target_filesize",
	"target-filesize": "target_filesize",
	"a":               "audio_br",
	"audio-br":        "audio_br",
	"c":               "codec",
	"codec":           "codec",
	"v":               "verbose",
	"verbose":         "verbose",
	"x":               "crop",
	"crop":            "crop",
	"r":               "resolution",
	"resolution":      "resolution",
	"f":               "framerate",
	"framerate":       "framerate",
	"an":              "no_audio",
	"no-audio":        "no_audio",
	"amix":            "amix",
	"amix-normalize":  "amix_normalize",
	"astreams":        "astreams",
	"config":          "config",
	"no-config":       "no_config",
	"web":             "web",
	"p":               "port",
	"port":            "port",
}

// validConfigKeys lists every setting allowed in a JSON configuration file.
var validConfigKeys = []string{
	"amix",
	"amix_normalize",
	"approx",
	"astreams",
	"audio_br",
	"codec",
	"config",
	"crop",
	"dry_run",
	"filename",
	"filename_times",
	"framerate",
	"from",
	"no_audio",
	"no_config",
	"output",
	"port",
	"resolution",
	"target_filesize",
	"to",
	"verbose",
	"web",
}

// flexString unmarshals a JSON string or number (e.g. "resolution": 720 or "720") as a string.
type flexString string

func (f *flexString) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		*f = flexString(s)
		return nil
	}
	var n float64
	if err := json.Unmarshal(data, &n); err == nil {
		*f = flexString(strconv.FormatFloat(n, 'f', -1, 64))
		return nil
	}
	return fmt.Errorf("expected string or number, got %s", string(data))
}

// flexStreams unmarshals --astreams from either a CSV string ("0,2") or a JSON array ([0, 2]).
type flexStreams struct {
	values []int
	set    bool
}

func (f *flexStreams) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		vals, set, err := parseAstreamsCSV(s)
		if err != nil {
			return err
		}
		f.values, f.set = vals, set
		return nil
	}

	var items []any
	if err := json.Unmarshal(data, &items); err == nil {
		if len(items) == 0 {
			f.values, f.set = []int{}, true
			return nil
		}
		parts := make([]string, 0, len(items))
		for _, item := range items {
			switch n := item.(type) {
			case float64:
				if n != float64(int(n)) {
					return invalidAstreamsErr(items)
				}
				parts = append(parts, strconv.Itoa(int(n)))
			case string:
				parts = append(parts, n)
			default:
				return invalidAstreamsErr(items)
			}
		}
		vals, set, err := parseStreamParts(parts, items)
		if err != nil {
			return err
		}
		f.values, f.set = vals, set
		return nil
	}

	return invalidAstreamsErr(string(data))
}

// fileConfig uses pointer fields so omitted keys (nil) stay distinct from explicit false or 0.
type fileConfig struct {
	Output         *string      `json:"output"`
	FilenameTimes  *bool        `json:"filename_times"`
	Approx         *bool        `json:"approx"`
	DryRun         *bool        `json:"dry_run"`
	From           *flexString  `json:"from"`
	To             *flexString  `json:"to"`
	TargetFilesize *float64     `json:"target_filesize"`
	AudioBitrate   *float64     `json:"audio_br"`
	Codec          *string      `json:"codec"`
	Verbose        *bool        `json:"verbose"`
	Crop           *string      `json:"crop"`
	Resolution     *flexString  `json:"resolution"`
	Framerate      *int         `json:"framerate"`
	NoAudio        *bool        `json:"no_audio"`
	Amix           *bool        `json:"amix"`
	AmixNormalize  *bool        `json:"amix_normalize"`
	AudioStreams   *flexStreams `json:"astreams"`
	Config         *string      `json:"config"`
	NoConfig       *bool        `json:"no_config"`
	Filename       *string      `json:"filename"`
	Web            *bool        `json:"web"`
	Port           *int         `json:"port"`
}

// fillMissing copies non-nil fields from base into dst without overwriting fields already set in dst.
func (dst *fileConfig) fillMissing(base fileConfig) {
	if dst.Output == nil {
		dst.Output = base.Output
	}
	if dst.FilenameTimes == nil {
		dst.FilenameTimes = base.FilenameTimes
	}
	if dst.Approx == nil {
		dst.Approx = base.Approx
	}
	if dst.DryRun == nil {
		dst.DryRun = base.DryRun
	}
	if dst.From == nil {
		dst.From = base.From
	}
	if dst.To == nil {
		dst.To = base.To
	}
	if dst.TargetFilesize == nil {
		dst.TargetFilesize = base.TargetFilesize
	}
	if dst.AudioBitrate == nil {
		dst.AudioBitrate = base.AudioBitrate
	}
	if dst.Codec == nil {
		dst.Codec = base.Codec
	}
	if dst.Verbose == nil {
		dst.Verbose = base.Verbose
	}
	if dst.Crop == nil {
		dst.Crop = base.Crop
	}
	if dst.Resolution == nil {
		dst.Resolution = base.Resolution
	}
	if dst.Framerate == nil {
		dst.Framerate = base.Framerate
	}
	if dst.NoAudio == nil {
		dst.NoAudio = base.NoAudio
	}
	if dst.Amix == nil {
		dst.Amix = base.Amix
	}
	if dst.AmixNormalize == nil {
		dst.AmixNormalize = base.AmixNormalize
	}
	if dst.AudioStreams == nil {
		dst.AudioStreams = base.AudioStreams
	}
	if dst.Web == nil {
		dst.Web = base.Web
	}
	if dst.Port == nil {
		dst.Port = base.Port
	}
}

// findDefaultConfig looks for ffmpeg4discord/ffmpeg4discord.json under os.UserConfigDir().
func findDefaultConfig(userConfigDir func() (string, error), logger *log.Logger) (string, bool) {
	dir, err := userConfigDir()
	if err != nil {
		logger.Printf("no default configuration files found (%v)", err)
		return "", false
	}

	conf := filepath.Join(dir, "ffmpeg4discord", "ffmpeg4discord.json")
	logger.Printf("checking for %s", conf)
	info, err := os.Stat(conf)
	if err == nil && !info.IsDir() {
		logger.Printf("default config file found at %s", conf)
		return conf, true
	}

	logger.Print("no default configuration files found")
	return "", false
}

// loadConfigChain reads startPath and follows any nested "config" key without looping on cycles.
// Values in an outer config file override values in the config file it points to.
func loadConfigChain(startPath string, availableCodecs []string) (fileConfig, error) {
	visited := make(map[string]bool)
	var merged fileConfig
	nextPath := startPath

	for nextPath != "" {
		absPath, err := filepath.Abs(nextPath)
		if err != nil {
			return fileConfig{}, fmt.Errorf("resolve config path %q: %w", nextPath, err)
		}
		if visited[absPath] {
			break
		}
		visited[absPath] = true

		cfg, err := readConfigFile(absPath, availableCodecs)
		if err != nil {
			return fileConfig{}, err
		}

		merged.fillMissing(cfg)
		if cfg.Config != nil {
			nextPath = *cfg.Config
		} else {
			nextPath = ""
		}
	}

	return merged, nil
}

func readConfigFile(path string, availableCodecs []string) (fileConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return fileConfig{}, err
	}

	// Check raw keys first so unknown settings get a helpful "Did you mean...?" suggestion.
	var rawKeys map[string]json.RawMessage
	if err := json.Unmarshal(data, &rawKeys); err != nil {
		return fileConfig{}, fmt.Errorf("parse config %s: %w", path, err)
	}
	for key := range rawKeys {
		if !slices.Contains(validConfigKeys, key) {
			msg := fmt.Sprintf("%s has an unknown setting %q.", path, key)
			if suggestion := closestMatch(key, validConfigKeys); suggestion != "" {
				msg += fmt.Sprintf(" Did you mean %q?", suggestion)
			}
			return fileConfig{}, fmt.Errorf("%s", msg)
		}
	}

	var cfg fileConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return fileConfig{}, fmt.Errorf("parse config %s: %w", path, err)
	}
	if cfg.Codec != nil && !slices.Contains(availableCodecs, *cfg.Codec) {
		return fileConfig{}, fmt.Errorf(
			"%s: argument -c/--codec: invalid choice: %q (choose from %s)",
			path, *cfg.Codec, strings.Join(availableCodecs, ", "),
		)
	}
	return cfg, nil
}

func applyConfig(args *Args, cfg fileConfig, explicit map[string]bool) {
	if cfg.Output != nil && !explicit["output"] {
		args.Output = *cfg.Output
	}
	if cfg.FilenameTimes != nil && !explicit["filename_times"] {
		args.FilenameTimes = *cfg.FilenameTimes
	}
	if cfg.Approx != nil && !explicit["approx"] {
		args.Approx = *cfg.Approx
	}
	if cfg.DryRun != nil && !explicit["dry_run"] {
		args.DryRun = *cfg.DryRun
	}
	if cfg.From != nil && !explicit["from"] {
		args.Start = string(*cfg.From)
	}
	if cfg.To != nil && !explicit["to"] {
		args.End = string(*cfg.To)
	}
	if cfg.TargetFilesize != nil && !explicit["target_filesize"] {
		args.TargetFilesize = *cfg.TargetFilesize
	}
	if cfg.AudioBitrate != nil && !explicit["audio_br"] {
		args.AudioBitrate = *cfg.AudioBitrate
	}
	if cfg.Codec != nil && !explicit["codec"] {
		args.Codec = *cfg.Codec
	}
	if cfg.Verbose != nil && !explicit["verbose"] {
		args.Verbose = *cfg.Verbose
	}
	if cfg.Crop != nil && !explicit["crop"] {
		args.Crop = *cfg.Crop
	}
	if cfg.Resolution != nil && !explicit["resolution"] {
		args.Resolution = string(*cfg.Resolution)
	}
	if cfg.Framerate != nil && !explicit["framerate"] {
		args.Framerate = *cfg.Framerate
	}
	if cfg.NoAudio != nil && !explicit["no_audio"] {
		args.NoAudio = *cfg.NoAudio
	}
	if cfg.Amix != nil && !explicit["amix"] {
		args.Amix = *cfg.Amix
	}
	if cfg.AmixNormalize != nil && !explicit["amix_normalize"] {
		args.AmixNormalize = *cfg.AmixNormalize
	}
	if cfg.AudioStreams != nil && !explicit["astreams"] {
		args.AudioStreams = cfg.AudioStreams.values
		args.AudioStreamsSet = cfg.AudioStreams.set
	}
	if cfg.Web != nil && !explicit["web"] {
		args.Web = *cfg.Web
	}
	if cfg.Port != nil && !explicit["port"] {
		args.Port = *cfg.Port
	}
}

// closestMatch returns the candidate most similar to target, or "" if none is close enough.
func closestMatch(target string, candidates []string) string {
	best := ""
	bestDist := 0
	for _, candidate := range candidates {
		dist := levenshtein(target, candidate)
		maxLen := max(len(target), len(candidate))
		// Require at least 60% similarity, roughly matching Python's difflib cutoff.
		if float64(maxLen-dist)/float64(maxLen) >= 0.6 {
			if best == "" || dist < bestDist {
				best = candidate
				bestDist = dist
			}
		}
	}
	return best
}

func levenshtein(a, b string) int {
	if len(a) == 0 {
		return len(b)
	}
	if len(b) == 0 {
		return len(a)
	}
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		curr := make([]int, len(b)+1)
		curr[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			curr[j] = min(curr[j-1]+1, prev[j]+1, prev[j-1]+cost)
		}
		prev = curr
	}
	return prev[len(b)]
}
